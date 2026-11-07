// Package cfggen generates the mgmt_cfg, system_cfg and blocked_sta pushed
// to managed APs.
//
// The output format is documented in docs/system-cfg.md: what a UniFi AP
// expects to receive, as observed on U7 Pro Max APs (firmware 8.7.11) that
// were previously managed by UniFi Network Application 10.6.109. During
// development the generator reproduced the APs' running /tmp/system.cfg line
// for line, in order. Only configurations verified that way are implemented;
// anything else returns ErrUnsupported rather than a guess, because pushing
// a wrong config is worse than pushing none. cfggen_test.go checks the
// output for a synthetic site against golden files in testdata/.
package cfggen

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/aquarat/ap-coordinator-lite/internal/controller"
	"github.com/aquarat/ap-coordinator-lite/internal/store"
)

type Generator struct {
	st *store.Store
}

func New(st *store.Store) *Generator { return &Generator{st: st} }

// ErrUnsupported marks configurations outside what has been verified.
var ErrUnsupported = errors.New("cfggen: unsupported")

func unsupported(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrUnsupported, fmt.Sprintf(format, a...))
}

// Inputs is everything the generator reads, gathered from the store.
type Inputs struct {
	Device   *store.Device
	Devices  []*store.Device
	WLANs    []store.Object // creation order
	Networks []store.Object
	Settings map[string]store.Doc
	Clients  []*store.Client
}

func (g *Generator) inputs(ctx context.Context, dev *store.Device) (*Inputs, error) {
	in := &Inputs{Device: dev, Settings: map[string]store.Doc{}}
	var err error
	if in.Devices, err = g.st.Devices(ctx); err != nil {
		return nil, err
	}
	if in.WLANs, err = g.st.WLANs(ctx); err != nil {
		return nil, err
	}
	if in.Networks, err = g.st.Networks(ctx); err != nil {
		return nil, err
	}
	if in.Settings, err = g.st.AllSettings(ctx); err != nil {
		return nil, err
	}
	if in.Clients, err = g.st.Clients(ctx); err != nil {
		return nil, err
	}
	return in, nil
}

// Render implements controller.ConfigSource. It is pure: it never writes.
func (g *Generator) Render(ctx context.Context, dev *store.Device, cfgversion string) (*controller.Provision, error) {
	in, err := g.inputs(ctx, dev)
	if err != nil {
		return nil, err
	}
	return RenderInputs(in, cfgversion)
}

// RenderInputs renders from explicit inputs (used by tests).
func RenderInputs(in *Inputs, cfgversion string) (*controller.Provision, error) {
	sys, meta, err := systemCfg(in)
	if err != nil {
		return nil, err
	}
	return &controller.Provision{
		MgmtCfg:    mgmtCfg(in, cfgversion),
		SystemCfg:  strings.Join(sys, "\n") + "\n",
		BlockedSta: blockedSta(in),
		CfgVersion: cfgversion,
		ConfigMeta: meta,
	}, nil
}

// ---- mgmt_cfg (docs/protocol.md §4.1) ----

func mgmtCfg(in *Inputs, cfgversion string) string {
	d := in.Device.Doc
	host := "unifi"
	if u, err := url.Parse(d.String("inform_url")); err == nil && u.Hostname() != "" {
		host = u.Hostname()
	}
	led := ledOn(d, in.Settings["mgmt"])
	lines := []string{
		"capability=notif,notif-assoc-stat",
		"selfrun_guest_mode=pass",
		"cfgversion=" + cfgversion,
		"led_enabled=" + tf(led),
		"stun_url=stun://" + host + ":3478/",
		"mgmt_url=https://" + host + ":8443/manage/site/default",
		"use_aes_gcm=true",
		"report_crash=true",
	}
	return strings.Join(lines, "\n") + "\n"
}

func ledOn(d, mgmt store.Doc) bool {
	switch d.String("led_override") {
	case "on":
		return true
	case "off":
		return false
	}
	return mgmt.Bool("led_enabled", true)
}

// blockedSta lists blocked clients, one MAC per line (docs/system-cfg.md §6.17).
func blockedSta(in *Inputs) string {
	var macs []string
	for _, c := range in.Clients {
		if c.Blocked {
			macs = append(macs, c.MAC)
		}
	}
	sort.Strings(macs)
	return strings.Join(macs, "\n")
}

// ---- helpers ----

func en(b bool) string {
	if b {
		return "enabled"
	}
	return "disabled"
}

func tf(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

// str formats a JSON value the way the controller prints it (integers
// without a decimal point); def when absent.
func str(d store.Doc, k, def string) string {
	v, ok := d[k]
	if !ok || v == nil {
		return def
	}
	return vstr(v)
}

func vstr(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case float64:
		if t == float64(int64(t)) {
			return strconv.FormatInt(int64(t), 10)
		}
		return strconv.FormatFloat(t, 'f', -1, 64)
	case int:
		return strconv.Itoa(t)
	case bool:
		return tf(t)
	}
	return fmt.Sprint(v)
}

func clone(d store.Doc) store.Doc {
	out := make(store.Doc, len(d))
	for k, v := range d {
		out[k] = v
	}
	return out
}

// out collects lines; nil values are skipped (an unset option produces no
// line at all, matching the files the APs run).
type out struct{ lines []string }

func (o *out) hdr(h string) { o.lines = append(o.lines, h) }

// kv("p", v) writes "p=v"; kv("p", k1, v1, k2, v2...) writes "p.k1=v1"...
func (o *out) kv(prefix string, args ...any) {
	if len(args) == 1 {
		if args[0] != nil {
			o.lines = append(o.lines, prefix+"="+vstr(args[0]))
		}
		return
	}
	for i := 0; i+1 < len(args); i += 2 {
		if args[i+1] != nil {
			o.lines = append(o.lines, prefix+"."+args[i].(string)+"="+vstr(args[i+1]))
		}
	}
}

// ---- Java HashSet iteration order (docs/system-cfg.md §9) ----

func javaHashOrder[T comparable](items []T, hash func(T) uint32) []T {
	seen := map[T]bool{}
	var uniq []T
	for _, i := range items {
		if !seen[i] {
			seen[i] = true
			uniq = append(uniq, i)
		}
	}
	capacity := 16
	for float64(len(uniq)) > float64(capacity)*0.75 {
		capacity *= 2
	}
	bucket := func(i T) uint32 {
		h := hash(i)
		return (h ^ (h >> 16)) & uint32(capacity-1)
	}
	sort.SliceStable(uniq, func(a, b int) bool { return bucket(uniq[a]) < bucket(uniq[b]) })
	return uniq
}

func javaStringHash(s string) uint32 {
	var h uint32
	for _, c := range s { // UTF-16 code units; MACs are ASCII
		h = 31*h + uint32(c)
	}
	return h
}

func intHashSet(v []int) []int {
	return javaHashOrder(v, func(i int) uint32 { return uint32(int32(i)) })
}
func strHashSet(v []string) []string { return javaHashOrder(v, javaStringHash) }

// ---- device capabilities (docs/system-cfg.md §2) ----

type caps struct{ wifi, wifi2, fw, fw3 uint32 }

func capsOf(d store.Doc) caps {
	u := func(k string) uint32 { return uint32(int64(d.Int(k, 0))) }
	return caps{u("wifi_caps"), u("wifi_caps2"), u("fw_caps"), u("fw3_caps")}
}

func has(v, bit uint32) bool { return v&bit == bit }

func (c caps) supportVwire() bool                { return has(c.wifi, 1) }
func (c caps) supportBandsteering() bool         { return has(c.wifi, 4) }
func (c caps) bgaFilterCap() bool                { return has(c.wifi, 64) }
func (c caps) supportMeshv3() bool               { return has(c.wifi, 1) && has(c.wifi, 2048) }
func (c caps) supportElement() bool              { return has(c.wifi, 32768) }
func (c caps) qcaVapNomenclatureV2() bool        { return has(c.wifi, 536870912) }
func (c caps) onlyPsc6g() bool                   { return has(c.wifi, 1073741824) }
func (c caps) supportsMlo() bool                 { return has(c.wifi2, 1) }
func (c caps) supportsGreenAp() bool             { return has(c.wifi2, 4) }
func (c caps) supportsAcsDfs() bool              { return has(c.wifi2, 16) }
func (c caps) supportsAssistedRoaming() bool     { return has(c.wifi2, 32) }
func (c caps) advertiseDeviceNameInBeacon() bool { return has(c.wifi2, 64) }
func (c caps) switchSection() bool               { return has(c.fw, 16) }
func (c caps) supportSyslogEncryption() bool     { return has(c.fw, 16777216) }
func (c caps) supportsMulticastInspect() bool    { return has(c.fw3, 128) }
func (c caps) supportsPathMonitoring() bool      { return has(c.fw3, 64) }

// Model-table properties the controller keeps outside the device document.
// Only the U7 Pro Max (firmware 8.7.11) has been verified.
type modelProps struct {
	ledBar, analyticsToggle, qosMarkBits, qcaWifiFullApply, openHostapd bool
}

var models = map[string]modelProps{
	"U7PROMAX": {ledBar: true, analyticsToggle: true, qosMarkBits: true, qcaWifiFullApply: false, openHostapd: false},
}

// POSIX TZ strings exactly as the controller's timezones.json has them
// (they differ from tzdata's footers, e.g. London's lacks "/1").
var posixTZ = map[string]string{
	"Europe/London": "GMT0BST,M3.5.0,M10.5.0",
	"UTC":           "UTC0",
	"Etc/UTC":       "UTC0",
}

// ---- the generator ----

type wlan struct {
	d               store.Doc // transformed copy for this radio
	id              string
	radio           store.Doc
	radioName, band string
	athdev          string
	vapIdxOnRadio   int
	sectionIndex    int
	firstOnRadio    bool
	mldIndex        int
	hasMld          bool
}

type bridge struct {
	vlan                     int
	ports                    []string
	isGuest, isTrunk, isMgmt bool
	name                     string
	sectionIndex             int
	portsMeta                [][2]any // (device name, port index)
}

type wlanIf struct {
	name, band, mld string
	isGuest, vlanOn bool
	up              string
}

var hostnameRe = []struct {
	re  *regexp.Regexp
	rep string
}{
	{regexp.MustCompile(`\++$`), "-Plus"},
	{regexp.MustCompile(`\++`), "-Plus-"},
	{regexp.MustCompile(`[^0-9A-Za-z\-]`), ""},
	{regexp.MustCompile(`^-+`), ""},
}

var serviceWLAN = regexp.MustCompile(`^(vport-[0-9A-Fa-f]{12}|vwire-(?:[0-9A-Fa-f]{12}|[0-9a-f]{16})|element-[0-9a-f]{16})$`)

func systemCfg(in *Inputs) ([]string, map[string]any, error) {
	dev := in.Device
	d := dev.Doc
	model, ok := models[d.String("model")]
	if !ok {
		return nil, nil, unsupported("model %q has not been verified", d.String("model"))
	}
	if t := d.String("type"); t != "" && t != "uap" {
		return nil, nil, unsupported("device type %q", t)
	}
	c := capsOf(d)
	S := in.Settings
	mgmt, superMgmt, conn := S["mgmt"], S["super_mgmt"], S["connectivity"]
	radioAI, elementSet, rsys, ntp, locale := S["radio_ai"], S["element_adopt"], S["rsyslogd"], S["ntp"], S["locale"]
	country := str(S["country"], "code", "840")
	ctrl := S["_controller"]
	site := S["_site"]
	siteID := d.String("site_id")
	if siteID == "" {
		siteID = site.String("_id")
	}
	const mgmtDev = "br0"
	o := &out{}

	// ---- prep: bridges, VLAN devices ----
	vlandevs := []string{"eth0"}
	var uplinkEth []string
	var bridges []*bridge
	bridgeAdd := func(vlan int, name string, guest, trunk, mgmtf bool) {
		var b *bridge
		for _, x := range bridges {
			if x.vlan == vlan {
				b = x
			}
		}
		if b == nil {
			b = &bridge{vlan: vlan}
			bridges = append(bridges, b)
		}
		if !slices.Contains(b.ports, name) {
			b.ports = append(b.ports, name)
		}
		b.isGuest = b.isGuest || guest
		b.isTrunk = b.isTrunk || trunk
		b.isMgmt = b.isMgmt || mgmtf
	}
	netByID := map[string]store.Doc{}
	var defaultLAN store.Doc
	for _, n := range in.Networks {
		netByID[n.ID] = n.Doc
		if defaultLAN == nil && (n.Doc.String("attr_hidden_id") == "LAN" || n.Doc.String("purpose") == "corporate") {
			defaultLAN = n.Doc
		}
	}
	netVLAN := func(n store.Doc) int {
		if n != nil && n.Bool("vlan_enabled", false) {
			return n.Int("vlan", 0)
		}
		return 0
	}
	if mnet := netByID[d.String("mgmt_network_id")]; mnet != nil && netVLAN(mnet) != netVLAN(defaultLAN) {
		return nil, nil, unsupported("management VLAN")
	}
	for _, v := range vlandevs {
		uplinkEth = append(uplinkEth, v)
		bridgeAdd(0, v, false, true, true)
	}

	// ---- radios and the WLANs deployed on each----
	radios := d.Docs("radio_table")
	sort.SliceStable(radios, func(i, j int) bool { return radios[i].String("name") < radios[j].String("name") })
	var siteWLANs, wlanConfs []store.Doc
	for _, w := range in.WLANs {
		wd := w.Doc
		if s := wd.String("site_id"); s != "" && s != siteID {
			continue
		}
		if !wd.Bool("enabled", false) {
			continue
		}
		siteWLANs = append(siteWLANs, wd)
		if len(wd.Strings("ap_group_ids")) > 0 {
			wlanConfs = append(wlanConfs, wd)
		}
	}
	var elementWLAN store.Doc
	if elementSet.Bool("enabled", false) && c.supportElement() {
		for _, w := range siteWLANs {
			if w.String("attr_hidden_id") == "element_wlan" {
				elementWLAN = w
				break
			}
		}
	}
	bandsOf := func(w store.Doc) []string {
		b := w.Strings("wlan_bands")
		if len(b) == 0 {
			b = []string{"2g", "5g"}
		}
		m := map[string]string{"2g": "ng", "5g": "na", "6g": "6e"}
		var out []string
		for _, x := range b {
			if v, ok := m[x]; ok {
				out = append(out, v)
			}
		}
		return out
	}
	var wlans []*wlan
	for _, r := range radios {
		band := str(r, "radio", "ng")
		var lst []store.Doc
		for _, w := range wlanConfs {
			if slices.Contains(bandsOf(w), band) {
				lst = append(lst, w)
			}
		}
		if elementWLAN != nil {
			lst = append(lst, elementWLAN)
		}
		for _, w := range lst {
			w2, err := perRadio(w, band)
			if err != nil {
				return nil, nil, err
			}
			wlans = append(wlans, &wlan{d: w2, id: w.String("_id"), radio: r, radioName: r.String("name"), band: band})
		}
	}
	addedWireless, err := applyWirelessMeta(c, d.Docs("config_meta"), metaDoc(d), wlans)
	if err != nil {
		return nil, nil, err
	}
	isMLD := func(w *wlan) bool { return c.supportsMlo() && w.d.Bool("mlo_enabled", false) && w.hasMld }
	var mldIdx []int
	if c.supportsMlo() {
		set := map[int]bool{}
		for _, w := range wlans {
			if w.d.Bool("mlo_enabled", false) && w.hasMld && !set[w.mldIndex] {
				set[w.mldIndex] = true
				mldIdx = append(mldIdx, w.mldIndex)
			}
		}
		sort.Ints(mldIdx)
	}
	var mldDevs []string
	for _, i := range mldIdx {
		mldDevs = append(mldDevs, fmt.Sprintf("mld%d", i))
	}
	for _, w := range wlans {
		if w.d.String("attr_hidden_id") == "element_wlan" && w.band == "ng" {
			vlandevs = append(vlandevs, w.athdev)
		}
	}

	var vlansIns []int
	var wlanIfs []*wlanIf
	mldPorts := map[string]bool{}
	for _, w := range wlans {
		wi := &wlanIf{name: w.athdev, band: w.band, isGuest: w.d.Bool("is_guest", false), up: "enabled"}
		if isMLD(w) {
			wi.mld = fmt.Sprintf("mld%d", w.mldIndex)
		}
		wlanIfs = append(wlanIfs, wi)
		net := netByID[str(w.d, "networkconf_id", "unknown")]
		netVlanOn := net != nil && net.Bool("vlan_enabled", false)
		vlanOn := netVlanOn || w.d.Bool("vlan_enabled", false)
		vlan := -1
		if vlanOn {
			if netVlanOn {
				vlan = net.Int("vlan", 2)
			} else {
				vlan = w.d.Int("vlan", 2)
			}
		}
		wi.vlanOn = vlanOn
		if str(w.radio, "tx_power_mode", "auto") != "disabled" {
			port := w.athdev
			if isMLD(w) {
				port = wi.mld
			}
			bv := 0
			if vlanOn {
				if model.qcaWifiFullApply {
					port = fmt.Sprintf("%s.%d", port, vlan)
				}
				bv = vlan
				vlansIns = append(vlansIns, vlan)
			}
			if isMLD(w) {
				if !mldPorts[port] {
					mldPorts[port] = true
					bridgeAdd(bv, port, wi.isGuest, false, false)
				}
			} else {
				bridgeAdd(bv, port, wi.isGuest, false, false)
			}
		}
		if !w.d.Bool("is_wds_uplink", false) && !model.openHostapd && isWPA2(w.d) {
			wi.up = "disabled"
		}
	}
	vlans := intHashSet(vlansIns)
	var vlanIfs []string
	for _, v := range vlans {
		for _, vd := range vlandevs {
			n := fmt.Sprintf("%s.%d", vd, v)
			bridgeAdd(v, n, false, false, false)
			vlanIfs = append(vlanIfs, n)
		}
	}
	var bridgeIfs []string
	for _, b := range bridges {
		switch {
		case b.isMgmt:
			b.name = "br0"
		case b.isTrunk:
			b.name = "br-trunk"
		default:
			b.name = fmt.Sprintf("br0.%d", b.vlan)
		}
		bridgeIfs = append(bridgeIfs, b.name)
	}
	addedBI, addedBP := applyBridgeMeta(metaDoc(d), bridges)

	// ---- emit ----
	o.hdr("# unifi")
	reporter := str(ctrl, "anonymous_controller_id", "unknown")
	o.kv("unifi", "version", str(ctrl, "version", "10.6.109"), "anonymous_controller_id", reporter,
		"anonymous_site_id", site["anonymous_id"], "reporterid", reporter, "siteid", siteID)
	idp := mgmt.Bool("unifi_idp_enabled", true)
	o.kv("unifi", "idp", en(idp))
	if idp {
		o.kv("unifi", "mcip", "239.254.127.63", "key", mgmt["x_mgmt_key"])
	}
	o.kv("unifi", "feature.always_send_crash_logs", "enabled")
	o.kv("unifi.cfgcap_info", "0x7")

	o.hdr("# system")
	if model.analyticsToggle {
		o.kv("system.analytics.status", en(superMgmt.Bool("enable_analytics", false)))
	}
	tzName := str(locale, "timezone", "UTC")
	posix, ok := posixTZ[tzName]
	if !ok {
		return nil, nil, unsupported("timezone %q has no verified POSIX string", tzName)
	}
	o.kv("system.timezone", posix)
	o.kv("locale.timezone", posix)
	if str(d, "resetbtn_enabled", "on") != "on" {
		o.kv("system.resetbtn", "disabled")
	}

	o.hdr("# users")
	o.kv("users.status", "enabled")
	o.kv("users.1", "name", str(mgmt, "x_ssh_username", "ui"), "password", mgmt["x_ssh_sha512passwd"], "status", "enabled")
	o.kv("users.2", "name", "nobody", "password", "x", "shell", "/bin/false", "status", "enabled")

	if model.ledBar {
		on := ledOn(d, mgmt) && !d.Bool("disabled", false)
		o.kv("ledbar.status", en(on))
		o.kv("ledbar.persistent", "true")
		if on {
			o.kv("ledbar.brightness", strconv.Itoa(255*d.Int("led_override_color_brightness", 100)/100))
			o.kv("ledbar.active", "3")
		}
	}

	if c.supportsMlo() && len(mldDevs) > 0 {
		o.hdr("# mlo")
		o.kv("mlo.status", "enabled")
		for _, i := range mldIdx {
			o.kv(fmt.Sprintf("mlo.%d", i+1), "devname", fmt.Sprintf("mld%d", i), "mode", "master")
		}
	}

	o.hdr("# wlans (radio)")
	o.kv("radio.status", "enabled")
	o.kv("radio.countrycode", country)
	o.kv("aaa.status", "enabled")
	o.kv("wireless.status", "enabled")
	outdoor := str(d, "outdoor_mode_override", "default")
	o.kv("radio.outdoor", en(outdoor == "on" || (outdoor == "default" && mgmt.Bool("outdoor_mode_enabled", false))))
	for ri, r := range radios {
		p := fmt.Sprintf("radio.%d", ri+1)
		band := str(r, "radio", "ng")
		chw := str(r, "ht", "20")
		txm := str(r, "tx_power_mode", "auto")
		cwm := "0"
		if chw != "20" && band == "ng" {
			cwm = "1"
		}
		o.kv(p, "phyname", r.String("name"), "ack.auto", "disabled", "acktimeout", "64", "ampdu.status", "enabled",
			"clksel", "1", "countrycode", country, "cwm.enable", "0", "cwm.mode", cwm,
			"forbiasauto", "0", "mode", "master", "rate.auto", "enabled", "rate.mcs", "auto", "rfscan", "disabled",
			"bcmc_l2_filter.status", "enabled", "bgscan.status", "disabled", "antenna.gain", str(r, "antenna_gain", "6"),
			"antenna", str(r, "antenna_id", "-1"), "txpower_mode", txm, "txpower", str(r, "tx_power", "auto"))
		defCh := map[string]string{"ng": "0", "na": "0", "6e": "37"}[band]
		ch := str(r, "channel", defCh)
		if band == "6e" && ch == "auto" && !c.onlyPsc6g() {
			ch = "37"
		}
		ieee := "11n"
		if band == "ng" {
			ieee += "g"
		} else {
			ieee += "a"
		}
		ieee += "ht" + chw
		if band == "6e" {
			freq := "0"
			if ch != "auto" {
				n, err := strconv.Atoi(ch)
				if err != nil {
					return nil, nil, unsupported("6 GHz channel %q", ch)
				}
				freq = strconv.Itoa(5950 + 5*n)
			}
			o.kv(p, "freq", freq, "ieee_mode", ieee)
		} else {
			o.kv(p, "channel", ch, "ieee_mode", ieee)
		}
		if c.supportsAcsDfs() {
			if band == "na" {
				dfs := false
				for _, rc := range radioAI.Docs("radios_configuration") {
					if rc.String("radio") == "na" && rc.Bool("dfs", false) {
						dfs = true
					}
				}
				o.kv(p, "acsdfs", en(dfs))
			}
			if str(r, "channel", defCh) == "auto" {
				for _, x := range radioAI.Docs("channels_blacklist") {
					if x.String("radio") == band {
						return nil, nil, unsupported("channel blacklist on %s (blklst order)", band)
					}
				}
			}
		}
		if c.supportsGreenAp() {
			g := "0"
			if d.Bool("green_ap_enabled", false) {
				g = "2"
			}
			o.kv(p, "green_ap", g)
		}
		o.kv(p, "hard_noisefloor.status", "disabled")
		var onRadio []*wlan
		hasFirst, minIdx := false, -1
		for _, w := range wlans {
			if w.radioName == r.String("name") {
				onRadio = append(onRadio, w)
				hasFirst = hasFirst || w.firstOnRadio
				if minIdx < 0 || w.vapIdxOnRadio < minIdx {
					minIdx = w.vapIdxOnRadio
				}
			}
		}
		for _, w := range onRadio {
			virt := w.vapIdxOnRadio > minIdx
			if hasFirst {
				virt = !w.firstOnRadio
			}
			vp := p
			if virt {
				vp = fmt.Sprintf("%s.virtual.%d", p, w.vapIdxOnRadio)
			}
			o.kv(vp, "devname", w.athdev, "status", en(txm != "disabled"))
			if virt {
				mode := "master"
				if w.d.Bool("is_wds_uplink", false) {
					mode = "managed"
				}
				o.kv(vp, "mode", mode)
			}
		}
	}

	for _, w := range wlans {
		a := fmt.Sprintf("aaa.%d", w.sectionIndex)
		wl := fmt.Sprintf("wireless.%d", w.sectionIndex)
		wd := w.d
		txm := str(w.radio, "tx_power_mode", "auto")
		port := w.athdev
		if isMLD(w) {
			port = fmt.Sprintf("mld%d", w.mldIndex)
		}
		br := "br0"
		for _, b := range bridges {
			if slices.Contains(b.ports, port) {
				br = b.name
				break
			}
		}
		pmf := map[string]int{"disabled": 0, "optional": 1, "required": 2}[wd.String("pmf_mode")]
		o.kv(a, "pmf.status", en(pmf != 0), "pmf.mode", strconv.Itoa(pmf))
		o.kv(a, "ft.status", en(wd.Bool("fast_roaming_enabled", false)))
		o.kv(a, "country_beacon", en(wd.Bool("country_beacon", false)))
		o.kv(a, "11k.status", en(wd.Bool("rrm_enabled", false)))
		if s := str(wd, "security", "open"); s != "wpapsk" {
			return nil, nil, unsupported("WLAN security %q", s)
		}
		wpaMode := str(wd, "wpa_mode", "auto")
		wpaInt, ok := map[string]int{"auto": 3, "wpa1": 1, "wpa2": 2}[wpaMode]
		if !ok {
			return nil, nil, unsupported("wpa_mode %q", wpaMode)
		}
		element := wd.String("attr_hidden_id") == "element_wlan"
		rekey := str(wd, "group_rekey", "3600")
		if element {
			rekey = "0"
		}
		status := "enabled"
		if txm == "disabled" || wd.Bool("is_wds_uplink", false) {
			status = "disabled"
		}
		eapol := "2"
		if wpaMode == "wpa1" {
			eapol = "1"
		}
		o.kv(a, "br.devname", br)
		o.kv(a, "devname", w.athdev, "driver", "madwifi", "ssid", wd.String("name"), "status", status,
			"verbose", "2", "wpa", strconv.Itoa(wpaInt), "eapol_version", eapol, "wpa.group_rekey", rekey,
			"p2p", en(wd.Bool("p2p", false)), "p2p_cross_connect", en(wd.Bool("p2p_cross_connect", false)),
			"proxy_arp", en(wd.Bool("proxy_arp", false)), "is_guest", tf(wd.Bool("is_guest", false)),
			"tdls_prohibit", en(wd.Bool("tdls_prohibit", false)), "bss_transition", en(wd.Bool("bss_transition", true)),
			"id", wd["short_id"])
		wpa3 := wd.Bool("wpa3_support", false) || w.band == "6e"
		psk := str(wd, "x_passphrase", "letmeinnow")
		if wpa3 {
			trans := wd.Bool("wpa3_transition", false)
			o.kv(a, "wpa3.support", "enabled", "wpa3.transition", en(trans))
			ft := wd.Bool("fast_roaming_enabled", false)
			if trans {
				ft = wd.Bool("wpa3_fast_roaming", false)
			}
			o.kv(a, "wpa3.ft.status", en(ft))
			if v := wd.Int("sae_anti_clogging", -1); v > 0 {
				o.kv(a, "sae.anti_clogging", strconv.Itoa(v))
			}
			if v := wd.Int("sae_sync", -1); v > 0 {
				o.kv(a, "sae.sync", strconv.Itoa(v))
			}
			if len(wd.Docs("sae_groups")) > 0 || len(wd.Docs("sae_psk")) > 0 || len(wd.Strings("sae_groups")) > 0 {
				return nil, nil, unsupported("SAE groups / per-client SAE PSKs")
			}
			if trans {
				o.kv(a, "wpa.psk", psk)
			} else {
				o.kv(a+".sae", "psk.1.psk", psk, "psk.1.mac", "ff:ff:ff:ff:ff:ff")
			}
		}
		mgmtKey := "WPA-PSK"
		if wpa3 {
			mgmtKey = "SAE"
		}
		o.kv(a, "wpa.key.1.mgmt", mgmtKey, "wpa.psk", psk)
		pairwise := "CCMP"
		switch enc := str(wd, "wpa_enc", "auto"); enc {
		case "auto":
			if wpaInt == 1 && !wpa3 {
				pairwise = "TKIP CCMP"
			}
		default:
			pairwise = strings.ToUpper(enc)
		}
		o.kv(a, "wpa.1.pairwise", pairwise)
		cipher, ok := map[string]string{"auto": "AES-128-CMAC", "aes-128-cmac": "AES-128-CMAC", "bip-gmac-256": "BIP-GMAC-256"}[str(wd, "pmf_cipher", "auto")]
		if !ok {
			return nil, nil, unsupported("pmf_cipher %q", wd.String("pmf_cipher"))
		}
		o.kv(a, "pmf.cipher", cipher)
		if wd.Bool("radius_mac_auth_enabled", false) {
			return nil, nil, unsupported("RADIUS MAC auth")
		}
		o.kv(a, "radius.macacl.status", "disabled")
		o.kv(a, "hide_ssid", tf(wd.Bool("hide_ssid", false)))

		service := element || serviceWLAN.MatchString(wd.String("name"))
		legacyB, _, _ := minrateGroup(wd.Int("minrate_ng_data_rate_kbps", 1000))
		no2 := false
		if wd.Bool("no2ghz_oui", false) && w.band == "ng" {
			for _, x := range wlans {
				if x.band == "na" && x.d.String("name") == wd.String("name") {
					no2 = true
				}
			}
		}
		pureg := "1"
		if w.band == "ng" && legacyB {
			pureg = "0"
		}
		usage := "user"
		if wd.Bool("is_guest", false) {
			usage = "guest"
		}
		mcastEnh := "0"
		if wd.Bool("mcastenhance_enabled", false) {
			mcastEnh = "1"
		}
		o.kv(wl, "mode", "master", "devname", w.athdev, "id", wd["short_id"], "status", en(txm != "disabled"),
			"authmode", "1", "l2_isolation", en(wd.Bool("l2_isolation", wd.Bool("is_guest", false))),
			"is_guest", tf(wd.Bool("is_guest", false)), "security", "none", "addmtikie", "disabled",
			"ssid", wd.String("name"), "hide_ssid", tf(wd.Bool("hide_ssid", false)), "mac_acl.status", "enabled",
			"mac_acl.policy", "deny", "wmm", "enabled", "uapsd", en(wd.Bool("uapsd_enabled", false)),
			"parent", w.radioName, "puren", "0", "pureg", pureg, "usage", usage, "wds", "disabled",
			"mcast.enhance", mcastEnh, "multicast.inspect", tf(c.supportsMulticastInspect() && !service),
			"autowds", "disabled", "vport", "disabled", "vwire", "disabled", "schedule_enabled", "disabled",
			"no2ghz_oui", en(no2), "element_adopt", en(wd.Bool("element_adopt", false)))
		if wd.Bool("enhanced_iot", false) {
			o.kv(wl, "iot", "enabled", "qbssload", "disabled")
		}
		if isMLD(w) {
			o.kv(wl, "mld", fmt.Sprintf("mld%d", w.mldIndex))
		}
		if c.advertiseDeviceNameInBeacon() {
			o.kv(wl, "advertise_ap_name", en(wd.Bool("advertise_device_name_in_beacon", false)))
		}
		o.kv(wl, "mcastrate", str(wd, "mcast_rate", "auto"))
		if c.bgaFilterCap() {
			o.kv(wl, "bga_filter", "enabled")
		}
		dtDef := 3
		if w.band == "ng" {
			dtDef = 1
		}
		dt := dtDef
		if wd.String("dtim_mode") == "custom" {
			dt = wd.Int(map[string]string{"ng": "dtim_ng", "na": "dtim_na", "6e": "dtim_6e"}[w.band], dtDef)
		}
		o.kv(wl, "dtim_period", strconv.Itoa(dt))
		if w.band == "ng" || (w.band == "na" && wd.Bool("minrate_na_enabled", false)) {
			var rate, beacon int
			var adv bool
			if w.band == "ng" {
				rate = wd.Int("minrate_ng_data_rate_kbps", 1000)
				_, _, b := minrateGroup(rate)
				beacon = rate
				if b > 0 {
					beacon = b
				}
				adv = wd.Bool("minrate_ng_advertising_rates", false)
			} else {
				rate = wd.Int("minrate_na_data_rate_kbps", 6000)
				beacon = rate
				adv = wd.Bool("minrate_na_advertising_rates", false)
			}
			o.kv(wl, "minrate_data", strconv.Itoa(rate), "beacon_rate", strconv.Itoa(beacon), "mgmt_rate", strconv.Itoa(beacon))
			if w.band == "ng" {
				_, cck, _ := minrateGroup(rate)
				o.kv(wl, "minrate_cck_rates.status", tf(cck))
			}
			if adv {
				o.kv(wl, "minrate_below_disable", "true")
			}
		}
		if c.supportsAssistedRoaming() && (w.band == "na" || w.band == "6e") && !element {
			if w.band == "6e" && wd.Bool("roaming_assistant_6e_enabled", false) {
				o.kv(wl+".btm_disassoc", "status", "enabled", "threshold", str(wd, "roaming_assistant_6e_rssi", "-88"))
			}
			if w.band == "na" && wd.Bool("roaming_assistant_na_enabled", false) {
				o.kv(wl+".btm_disassoc", "status", "enabled", "threshold", str(wd, "roaming_assistant_na_rssi", "-75"))
			}
		}
		if wd.Bool("iapp_enabled", true) && wd.String("x_iapp_key") != "" {
			o.kv(a, "iapp_key", wd.String("x_iapp_key"))
		}
	}

	o.hdr("# mesh")
	if c.supportMeshv3() {
		o.kv("mesh", "status", "enabled", "version", "3", "essid", conn["x_mesh_essid"], "psk", conn["x_mesh_psk"])
	} else {
		o.kv("mesh", "status", "disabled")
	}
	if c.supportBandsteering() {
		o.hdr("# bandsteering")
		if m := str(d, "bandsteering_mode", "off"); m != "off" {
			return nil, nil, unsupported("band steering %q", m)
		}
		o.kv("bandsteering", "status", "disabled")
	}
	o.hdr("# stamgr")
	o.kv("stamgr", "status", "disabled")

	o.hdr("# connectivity")
	if c.supportVwire() && conn.Bool("enabled", true) {
		o.kv("connectivity.status", "enabled")
		if len(uplinkEth) > 0 {
			o.kv("connectivity", "uplink_eth", uplinkEth[0])
		}
		o.kv("connectivity", "uplink_bridge", "br0")
	} else {
		o.kv("connectivity.status", "disabled")
	}

	o.hdr("# vlan")
	if len(vlandevs) > 0 && len(vlans) > 0 {
		o.kv("vlan.status", "enabled")
		k := 1
		for _, v := range vlans {
			for _, vd := range vlandevs {
				o.kv(fmt.Sprintf("vlan.%d", k), "devname", vd, "id", strconv.Itoa(v))
				k++
			}
		}
	} else {
		o.kv("vlan.status", "disabled")
	}

	o.hdr("# bridge")
	o.kv("bridge.status", "enabled")
	for _, b := range bridges {
		bp := fmt.Sprintf("bridge.%d", b.sectionIndex)
		o.kv(bp, "devname", b.name, "fd", "1", "stp.status", "disabled")
		for _, pm := range b.portsMeta {
			o.kv(fmt.Sprintf("%s.port.%d.devname", bp, pm[1].(int)), pm[0].(string))
		}
	}

	if model.qosMarkBits {
		o.hdr("# mark")
		for n, m := range [][4]string{{"guest", "2", "30", "skb"}, {"vapid", "5", "11", "ubnt"}, {"associd", "11", "0", "ubnt"}} {
			o.kv(fmt.Sprintf("mark.%d", n+1), "name", m[0], "bits", m[1], "shift", m[2], "location", m[3])
		}
	}
	o.hdr("# qos")
	o.kv("qos", "status", "disabled")
	o.hdr("#bonding")
	o.kv("bonding.status", "disabled")

	type ifc struct{ name, promisc, up string }
	var ifs []ifc
	for _, n := range bridgeIfs {
		ifs = append(ifs, ifc{n, "", "enabled"})
	}
	ifs = append(ifs, ifc{"eth0", "enabled", "enabled"})
	for _, wi := range wlanIfs {
		ifs = append(ifs, ifc{wi.name, "enabled", wi.up})
	}
	for _, n := range vlanIfs {
		ifs = append(ifs, ifc{n, "", "enabled"})
	}
	for _, n := range mldDevs {
		ifs = append(ifs, ifc{n, "enabled", "enabled"})
	}
	var names []string
	for _, x := range ifs {
		names = append(names, x.name)
	}
	ncIdx, addedNC := netconfMeta(metaDoc(d), names)
	o.hdr("# netconf")
	o.kv("netconf.status", "enabled")
	for _, x := range ifs {
		var promisc any
		if x.promisc != "" {
			promisc = x.promisc
		}
		o.kv(fmt.Sprintf("netconf.%d", ncIdx[x.name]), "status", "enabled", "devname", x.name, "ip", "0.0.0.0",
			"autoip.status", "disabled", "promisc", promisc, "up", x.up)
	}

	// mac acl: clients locked to a *different* AP are denied here.
	devByMAC := map[string]*store.Device{}
	for _, x := range in.Devices {
		devByMAC[x.MAC] = x
	}
	clients := slices.Clone(in.Clients)
	sort.SliceStable(clients, func(i, j int) bool { return clients[i].MAC < clients[j].MAC })
	var lockedIns []string
	for _, cl := range clients {
		if cl.FixedAPMAC == "" || cl.FixedAPMAC == dev.MAC {
			continue
		}
		if t := devByMAC[cl.FixedAPMAC]; t != nil && t.Doc.Bool("fixed_ap_available", false) {
			lockedIns = append(lockedIns, cl.MAC)
		}
	}
	locked := strHashSet(lockedIns)
	o.hdr("# mac acl")
	var aclWLANs []*wlan
	for _, w := range wlans {
		if w.d.Bool("mac_filter_enabled", false) {
			return nil, nil, unsupported("MAC filter lists")
		}
		if len(locked) > 0 {
			aclWLANs = append(aclWLANs, w)
		}
	}
	o.kv("macacl.status", en(len(aclWLANs) > 0))
	for n, w := range aclWLANs {
		mp := fmt.Sprintf("macacl.%d", n+1)
		o.kv(mp, "status", "enabled", "devname", w.athdev, "acl.status", "enabled", "acl.policy", "deny")
		for m, mac := range locked {
			o.kv(fmt.Sprintf("%s.acl.%d", mp, m+1), "status", "enabled", "mac", mac, "type", "lock2ap")
		}
	}

	o.hdr("# dhcpc")
	o.kv("dhcpc.status", "enabled")
	cn := store.Doc{}
	if m, ok := d["config_network"].(map[string]any); ok {
		cn = store.Doc(m)
	}
	if str(cn, "type", "dhcp") == "static" {
		return nil, nil, unsupported("static management IP")
	}
	o.kv("dhcpc.1", "status", "enabled", "devname", mgmtDev)
	o.hdr("# route")
	o.kv("route.status", "enabled")
	o.hdr("# resolv")
	o.kv("resolv.status", "enabled")
	if name, ok := d["name"].(string); ok {
		hn := name
		for _, r := range hostnameRe {
			hn = r.re.ReplaceAllString(hn, r.rep)
		}
		if len(hn) > 31 {
			hn = hn[:31]
		}
		if hn != "" {
			o.kv("resolv.host.1.name", hn)
		}
	}
	o.kv("resolv.nameserver.1.status", "disabled")
	o.kv("resolv.nameserver.2.status", "disabled")

	var eb []string
	seen := map[string]bool{}
	for _, wi := range wlanIfs {
		ifn := wi.name
		if wi.mld != "" {
			ifn = wi.mld
		}
		if seen[ifn] {
			continue
		}
		seen[ifn] = true
		if wi.vlanOn || wi.isGuest {
			eb = append(eb, "-t broute -A BROUTING -i "+ifn+" -p 802_1Q -j DROP")
		}
	}
	for _, v := range vlans {
		eb = append(eb, fmt.Sprintf("-t broute -A BROUTING --vlan-id %d -p 802_1Q -j DROP", v))
	}
	o.hdr("# ebtables")
	if len(eb) > 0 {
		o.kv("ebtables.status", "enabled")
		o.kv("ebtables.add_vlan.status", "disabled")
		for n, cmd := range eb {
			o.kv(fmt.Sprintf("ebtables.%d.cmd", n+1), cmd)
		}
	} else {
		o.kv("ebtables.status", "disabled")
	}

	o.hdr("# iptables")
	o.kv("iptables.status", "disabled")
	o.kv("ip6tables.status", "disabled")
	o.hdr("# redirector")
	o.kv("redirector.status", "disabled")
	o.hdr("# ipset")
	o.kv("ipset.status", "disabled")
	o.hdr("# dnsmasq")
	o.kv("dnsmasq.status", "disabled")

	// syslog. "this controller" remote syslog points at the inform IP, where
	// ap-coordinator-lite's receiver listens on 5514/udp (docs/syslog.md).
	rEn := rsys.Bool("enabled", false)
	thisC := rEn && rsys.Bool("this_controller", false)
	encOnly := rsys.Bool("this_controller_encrypted_only", false)
	if !(thisC && encOnly) || c.supportSyslogEncryption() {
		if !rEn || thisC || rsys.Bool("log_all_contents", false) {
			o.hdr("# syslog")
			lvl := "7"
			if rEn && rsys.Bool("debug", false) {
				lvl = "8"
			}
			o.kv("syslog", "status", "enabled", "level", lvl)
			if thisC {
				o.kv("syslog.remote", "encrypt", "enabled", "key", d["syslog_key"])
			}
			ip := str(d, "inform_ip", d.String("ip"))
			if rEn {
				if thisC {
					o.kv("syslog.remote", "ip", ip, "port", "5514", "status", "enabled")
				} else {
					o.kv("syslog.remote", "ip", str(rsys, "ip", ""), "port", str(rsys, "port", ""), "status", "enabled")
				}
			}
			if thisC {
				o.kv("netconsole", "host", ip, "port", "5514", "status", "enabled")
			} else if rsys.Bool("netconsole_enabled", false) {
				o.kv("netconsole", "host", str(rsys, "netconsole_host", ""), "port", str(rsys, "netconsole_port", ""), "status", "enabled")
			}
		}
	}

	o.hdr("# sshd")
	if mgmt.Bool("x_ssh_enabled", true) {
		o.kv("sshd", "status", "enabled", "auth.passwd", en(mgmt.Bool("x_ssh_auth_password_enabled", true)))
		if len(mgmt.Docs("x_ssh_keys")) > 0 {
			return nil, nil, unsupported("SSH keys")
		}
		if !mgmt.Bool("x_ssh_bind_wildcard", false) {
			o.kv("sshd.1", "status", "enabled")
			o.kv("sshd.1", "ifname", mgmtDev)
		}
	} else {
		o.kv("sshd", "status", "disabled")
		o.kv("sshd.1", "status", "enabled", "ifname", "lo")
	}

	var servers []string
	for k := 1; k <= 4; k++ {
		if s := ntp.String(fmt.Sprintf("ntp_server_%d", k)); s != "" {
			servers = append(servers, s)
		}
	}
	o.hdr("# ntpclient")
	if len(servers) > 0 {
		o.kv("ntpclient.status", "enabled")
		for k, s := range servers {
			o.kv(fmt.Sprintf("ntpclient.%d", k+1), "status", "enabled", "server", s)
		}
	} else {
		o.kv("ntpclient.status", "disabled")
	}

	o.hdr("# switch")
	if c.switchSection() {
		o.kv("switch", "status", "disabled")
		o.kv("switch", "vlan.status", "disabled")
		o.kv("switch", "jumboframes", en(d.Bool("jumboframe_enabled", false)))
		o.kv("switch.dot1x", "status", "disabled")
		nports := 1
		if et := d.Docs("ethernet_table"); len(et) > 0 {
			nports = et[0].Int("num_port", 1)
		}
		for p := 1; p <= nports; p++ {
			o.kv(fmt.Sprintf("switch.port.%d", p), "name", fmt.Sprintf("Port %d", p))
			o.kv(fmt.Sprintf("switch.port.%d", p), "opmode", "switch")
		}
	} else {
		o.kv("switch", "status", "disabled")
	}

	if c.supportsPathMonitoring() {
		o.hdr("# pathmon")
		for _, kv := range [][2]string{{"status", "enabled"}, {"interval", "5"}, {"timeout", "1000"}, {"ema_samples", "60"},
			{"size", "56"}, {"target.1.type", "gateway"}, {"target.2.type", "uplink"}} {
			o.kv("pathmon."+kv[0], kv[1])
		}
	}

	for _, w := range wlans {
		if w.d.Bool("fast_roaming_enabled", false) {
			o.hdr("# cron")
			o.kv("cron.status", "enabled")
			o.kv("cron.1", "status", "enabled", "user", str(mgmt, "x_ssh_username", "ui"))
			o.kv("cron.1.job.1", "status", "enabled", "schedule", "0 4 * * *", "cmd", "syswrapper.sh 11k-scan")
			break
		}
	}

	o.hdr("# DPI Fingerprint")
	o.hdr("# misc")
	flags := 0
	if c.qcaVapNomenclatureV2() {
		flags = 1
	}
	var meta map[string]any
	if len(addedWireless)+len(addedBI)+len(addedBP)+len(addedNC) > 0 {
		meta = mergedMeta(metaDoc(d), flags, addedWireless, addedBI, addedBP, addedNC)
	}
	return o.lines, meta, nil
}

// minrateGroup: 802.11b legacy
// support, CCK rates, fixed beacon rate (0 = none).
func minrateGroup(rate int) (legacy, cck bool, beacon int) {
	switch rate {
	case 1000, 2000, 5500, 11000:
		return true, true, 0
	case 6000, 9000:
		return true, true, 11000
	case 12000, 24000:
		return false, false, 0
	case 18000, 36000, 48000, 54000:
		return false, false, 24000
	}
	return false, false, 0
}

func isWPA2(w store.Doc) bool {
	s := w.String("security")
	return w.Bool("wpa3_support", false) || s == "wpapsk" || s == "wpaeap"
}

// perRadio adapts a WLAN for one radio. 6 GHz can't do
// WPA2/WPA3 transition, so it becomes WPA3-only with PMF required there.
func perRadio(w store.Doc, band string) (store.Doc, error) {
	w2 := clone(w)
	if w.String("security") != "wpapsk" {
		return nil, unsupported("WLAN %q security %q", w.String("name"), w.String("security"))
	}
	if w.Bool("wpa3_support", false) {
		if w.Bool("wpa3_transition", false) && band == "6e" {
			w2["wpa3_support"], w2["wpa3_transition"], w2["pmf_mode"] = true, false, "required"
		}
		w2["wpa_mode"] = "wpa2"
	}
	return w2, nil
}
