package web

import (
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/aquarat/ap-coordinator-lite/internal/store"
)

// Security presets, mapped to the UniFi wlanconf fields the generator reads.
var securityPresets = []struct{ ID, Label string }{
	{"wpa3", "WPA3 (SAE, PMF required)"},
	{"wpa2-wpa3", "WPA2/WPA3 transition"},
	{"wpa2", "WPA2 (PSK)"},
}

func securityOf(d store.Doc) string {
	switch {
	case d.Bool("wpa3_support", false) && d.Bool("wpa3_transition", false):
		return "wpa2-wpa3"
	case d.Bool("wpa3_support", false):
		return "wpa3"
	}
	return "wpa2"
}

type WLANView struct {
	store.Object
	Security string
	Bands    []string
	Network  string
	Element  bool // the controller's hidden adoption WLAN
}

func (s *Server) wlanViews(r *http.Request) ([]*WLANView, []store.Object, error) {
	wl, err := s.st.WLANs(r.Context())
	if err != nil {
		return nil, nil, err
	}
	nets, err := s.st.Networks(r.Context())
	if err != nil {
		return nil, nil, err
	}
	netName := map[string]string{}
	for _, n := range nets {
		label := n.Name
		if v := n.Doc.Int("vlan", 0); n.Doc.Bool("vlan_enabled", false) && v > 0 {
			label += fmt.Sprintf(" (VLAN %d)", v)
		}
		netName[n.ID] = label
	}
	var out []*WLANView
	for _, w := range wl {
		v := &WLANView{Object: w, Security: securityOf(w.Doc), Bands: w.Doc.Strings("wlan_bands"),
			Network: netName[w.Doc.String("networkconf_id")], Element: w.Doc.String("attr_hidden_id") == "element_wlan"}
		out = append(out, v)
	}
	return out, nets, nil
}

func (s *Server) wlans(w http.ResponseWriter, r *http.Request) {
	views, _, err := s.wlanViews(r)
	if err != nil {
		s.fail(w, r, 500, err)
		return
	}
	el, _ := s.st.Setting(r.Context(), "element_adopt")
	aps, _ := s.aps(r.Context())
	var unmanaged []string
	for _, a := range aps {
		if a.Mode != store.ModeManaged {
			unmanaged = append(unmanaged, a.Name)
		}
	}
	s.render(w, r, "wlans", map[string]any{"WLANs": views, "ElementOn": el.Bool("enabled", false), "Unmanaged": unmanaged})
}

// elementAdopt turns the hidden UniFi "Element" adoption WLAN on or off
// (setting element_adopt.enabled, as in the old controller). Off removes
// its VAP from every radio of managed APs (cfggen; TestElementDisabled).
func (s *Server) elementAdopt(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	on := r.FormValue("enabled") == "on"
	set, err := s.st.Setting(ctx, "element_adopt")
	if err != nil {
		s.fail(w, r, 500, err)
		return
	}
	if set == nil {
		set = store.Doc{"key": "element_adopt"}
	}
	set["enabled"] = on
	if err := s.st.PutSetting(ctx, "element_adopt", set); err != nil {
		s.fail(w, r, 500, err)
		return
	}
	s.st.Audit(ctx, userOf(r), "element adoption WLAN", map[bool]string{true: "enabled", false: "disabled"}[on])
	http.Redirect(w, r, "/wlans", http.StatusSeeOther)
}

func (s *Server) wlan(w http.ResponseWriter, r *http.Request) {
	views, nets, err := s.wlanViews(r)
	if err != nil {
		s.fail(w, r, 500, err)
		return
	}
	for _, v := range views {
		if v.ID == r.PathValue("id") {
			s.render(w, r, "wlan", map[string]any{"W": v, "Networks": nets, "Presets": securityPresets})
			return
		}
	}
	s.fail(w, r, 404, fmt.Errorf("no such WLAN"))
}

// wlanUpdate edits the fields the UI exposes. Changes only reach APs in
// managed mode (their cfgversion changes and they get a setparam).
func (s *Server) wlanUpdate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	wl, err := s.st.WLANs(ctx)
	if err != nil {
		s.fail(w, r, 500, err)
		return
	}
	var o *store.Object
	for i := range wl {
		if wl[i].ID == r.PathValue("id") {
			o = &wl[i]
		}
	}
	if o == nil {
		s.fail(w, r, 404, fmt.Errorf("no such WLAN"))
		return
	}
	if o.Doc.Bool("attr_no_edit", false) {
		s.fail(w, r, 400, fmt.Errorf("this WLAN is managed internally and cannot be edited"))
		return
	}
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, 400, err)
		return
	}
	d := o.Doc
	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" || len(name) > 32 {
		s.fail(w, r, 400, fmt.Errorf("SSID must be 1-32 characters"))
		return
	}
	pass := r.FormValue("x_passphrase")
	if pass != "" {
		if len(pass) < 8 || len(pass) > 63 {
			s.fail(w, r, 400, fmt.Errorf("passphrase must be 8-63 characters"))
			return
		}
		d["x_passphrase"] = pass
	}
	bands := r.Form["wlan_bands"]
	for _, b := range bands {
		if b != "2g" && b != "5g" && b != "6g" {
			s.fail(w, r, 400, fmt.Errorf("bad band %q", b))
			return
		}
	}
	if len(bands) == 0 {
		s.fail(w, r, 400, fmt.Errorf("pick at least one band"))
		return
	}
	sec := r.FormValue("security")
	if slices.Contains(bands, "6g") && sec == "wpa2" {
		s.fail(w, r, 400, fmt.Errorf("6 GHz requires WPA3; choose WPA3 or WPA2/WPA3"))
		return
	}
	switch sec {
	case "wpa3":
		d["wpa3_support"], d["wpa3_transition"], d["pmf_mode"] = true, false, "required"
	case "wpa2-wpa3":
		d["wpa3_support"], d["wpa3_transition"], d["pmf_mode"] = true, true, "optional"
	case "wpa2":
		d["wpa3_support"], d["wpa3_transition"], d["pmf_mode"] = false, false, "disabled"
	default:
		s.fail(w, r, 400, fmt.Errorf("unknown security %q", sec))
		return
	}
	d["name"] = name
	d["wlan_bands"] = bands
	// wlan_band is the legacy single-field form the controller also keeps.
	switch {
	case len(bands) == 1 && bands[0] == "2g":
		d["wlan_band"] = "2g"
	case len(bands) == 1 && bands[0] == "5g":
		d["wlan_band"] = "5g"
	default:
		d["wlan_band"] = "both"
	}
	if n := r.FormValue("networkconf_id"); n != "" {
		d["networkconf_id"] = n
	}
	for _, f := range []string{"enabled", "hide_ssid", "fast_roaming_enabled", "bss_transition", "mlo_enabled",
		"uapsd_enabled", "proxy_arp", "enhanced_iot", "l2_isolation"} {
		d[f] = r.FormValue(f) == "on"
	}
	o.Name = name
	if err := s.st.PutWLAN(ctx, *o); err != nil {
		s.fail(w, r, 500, err)
		return
	}
	s.st.Audit(ctx, userOf(r), "wlan update", fmt.Sprintf("%s %q security=%s bands=%v", o.ID, name, sec, bands))
	http.Redirect(w, r, "/wlans", http.StatusSeeOther)
}
