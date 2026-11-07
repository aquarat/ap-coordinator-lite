// Package demo runs ap-coordinator-lite against a simulated site: two
// U7 Pro Max APs and a handful of clients, all fictional. It backs the
// -demo flag, used to try the UI without hardware and to take the README
// screenshots.
//
// The site configuration in site/ is a mongoexport of a real UniFi Network
// Application 10.6.109 site with every identifier, name and secret replaced
// (internal/cfggen tests use it too). The traffic is invented here: informs
// shaped like the APs' real ones, fed through the same ingestion code as
// real informs (controller.IngestAt).
package demo

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/aquarat/ap-coordinator-lite/internal/controller"
	"github.com/aquarat/ap-coordinator-lite/internal/importer"
	"github.com/aquarat/ap-coordinator-lite/internal/store"
)

//go:embed site/*.json
var site embed.FS

type radioCfg struct {
	name, band     string // wifi0, ng
	channel, bw    int
	txPower, noise int
	cuBase, interf int
}

type vapCfg struct{ name, essid, radio string } // radio: wifi0..2

type apSim struct {
	mac, name, ip, hostname string
	radios                  []radioCfg
	vaps                    []vapCfg
	boot                    time.Time
	memStart, memPerDay     float64 // percent
	eth                     [2]int64
}

type clientSim struct {
	mac, alias, hostname, ip string
	essid, band              string // band: ng / na / 6e
	home                     int    // AP index
	roams                    bool   // moves to the other AP in the evening
	signal                   int    // typical dBm at its home AP
	activity                 float64
	nss                      int
	be, ax, mlo              bool
	sleeps                   bool // offline 01:00-07:00
	flaky                    string

	ap      int
	online  bool
	assoc   time.Time
	tx, rx  int64
	pkts    int64
	retries int64
	tries   int64
	dropped int64
}

// Sim drives the simulated APs.
type Sim struct {
	ctl     *controller.Controller
	st      *store.Store
	aps     []*apSim
	clients []*clientSim
	rng     *rand.Rand
	last    time.Time
}

var neighbours = []struct {
	bssid, essid, band string
	ch, bw, signal     int
}{
	{"64:7b:1e:00:00:09", "NeighbourNet", "ng", 1, 20, -78},
	{"64:7b:1e:00:00:0a", "NeighbourNet", "na", 36, 80, -84},
	{"28:ee:52:00:00:11", "BT-Hub-Example", "ng", 6, 20, -81},
	{"28:ee:52:00:00:12", "BT-Hub-Example", "na", 52, 80, -88},
	{"d8:47:32:00:00:21", "Flat3", "ng", 11, 20, -86},
	{"d8:47:32:00:00:22", "Flat3-5G", "na", 149, 80, -90},
	{"a0:ab:1b:00:00:31", "DIRECT-42-Printer", "ng", 6, 20, -74},
	{"3c:84:6a:00:00:41", "", "na", 100, 80, -91},
	{"f4:92:bf:00:00:51", "CoffeeShopGuest", "ng", 11, 20, -89},
	{"9c:53:22:00:00:61", "Neighbour6", "6e", 101, 160, -87},
}

// New builds the simulation for the two APs of the demo site.
func New(st *store.Store, ctl *controller.Controller) *Sim {
	now := time.Now()
	s := &Sim{ctl: ctl, st: st, rng: rand.New(rand.NewPCG(7, 11))}
	s.aps = []*apSim{
		{mac: "94:2a:6f:00:10:2e", name: "U7 Upstairs", ip: "192.168.1.125", hostname: "U7Upstairs",
			radios: []radioCfg{{"wifi0", "ng", 1, 20, 17, -95, 28, 14}, {"wifi1", "na", 36, 80, 20, -101, 9, 3}, {"wifi2", "6e", 37, 160, 20, -100, 3, 1}},
			boot:   now.Add(-9*24*time.Hour - 5*time.Hour), memStart: 46, memPerDay: 2.4},
		{mac: "94:2a:6f:00:20:aa", name: "U7 Downstairs", ip: "192.168.1.187", hostname: "U7Downstairs",
			radios: []radioCfg{{"wifi0", "ng", 11, 20, 17, -94, 31, 17}, {"wifi1", "na", 149, 80, 23, -100, 12, 4}, {"wifi2", "6e", 69, 160, 20, -100, 4, 1}},
			boot:   now.Add(-21*24*time.Hour - 2*time.Hour), memStart: 44, memPerDay: 0.1},
	}
	for _, a := range s.aps {
		a.vaps = []vapCfg{{"wifi0ap0", "HomeNet6", "wifi0"}, {"wifi0ap6", "HomeNet", "wifi0"}, {"wifi0ap8", "HomeIoT", "wifi0"},
			{"wifi1ap2", "HomeNet6", "wifi1"}, {"wifi1ap7", "HomeNet", "wifi1"}, {"wifi2ap4", "HomeNet6", "wifi2"}}
	}
	c := func(n int, alias, host, essid, band string, home int, sig int, act float64, nss int) *clientSim {
		return &clientSim{mac: fmt.Sprintf("02:11:22:00:00:%02x", n+0x10), alias: alias, hostname: host,
			ip: fmt.Sprintf("192.168.1.%d", 40+n), essid: essid, band: band, home: home, ap: home,
			signal: sig, activity: act, nss: nss, ax: band != "ng" || nss > 1}
	}
	s.clients = []*clientSim{
		c(0, "Work laptop", "work-laptop", "HomeNet6", "6e", 0, -52, 900e3, 2),
		c(1, "", "macbook-pro", "HomeNet6", "6e", 0, -58, 400e3, 2),
		c(2, "Phone (A)", "pixel-9", "HomeNet6", "na", 0, -61, 120e3, 2),
		c(3, "Phone (B)", "iphone", "HomeNet6", "na", 1, -57, 150e3, 2),
		c(4, "Tablet", "ipad", "HomeNet6", "na", 1, -63, 200e3, 2),
		c(5, "Lounge TV", "android-tv", "HomeNet", "na", 1, -55, 1.6e6, 2),
		c(6, "Games console", "steamdeck", "HomeNet6", "na", 1, -66, 600e3, 2),
		c(7, "Kitchen speaker", "speaker-kitchen", "HomeNet", "ng", 1, -60, 20e3, 1),
		c(8, "Thermostat", "thermostat", "HomeIoT", "ng", 1, -64, 400, 1),
		c(9, "Doorbell", "doorbell-cam", "HomeIoT", "ng", 1, -74, 60e3, 1),
		c(10, "Garden camera", "cam-garden", "HomeIoT", "ng", 1, -81, 80e3, 1),
		c(11, "Robot vacuum", "vacuum", "HomeIoT", "ng", 1, -69, 1e3, 1),
		c(12, "", "printer", "HomeNet", "ng", 0, -67, 200, 1),
		c(13, "E-reader", "kindle", "HomeNet", "na", 0, -70, 5e3, 1),
		c(14, "Smart plug (desk)", "plug-desk", "HomeIoT", "ng", 0, -58, 100, 1),
		c(15, "Watch", "watch", "HomeNet6", "na", 0, -68, 3e3, 1),
	}
	s.clients[0].be, s.clients[0].mlo, s.clients[1].be = true, true, true
	s.clients[2].roams, s.clients[3].roams, s.clients[4].roams = true, true, true
	s.clients[0].sleeps, s.clients[1].sleeps, s.clients[6].sleeps, s.clients[13].sleeps = true, true, true, true
	s.clients[10].flaky, s.clients[14].flaky = "auth", "dns"
	return s
}

// Seed loads the demo site into an empty store and names the clients.
func (s *Sim) Seed(ctx context.Context) error {
	dir, err := os.MkdirTemp("", "apc-demo-site-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	ents, _ := fs.ReadDir(site, "site")
	for _, e := range ents {
		b, _ := fs.ReadFile(site, "site/"+e.Name())
		if err := os.WriteFile(filepath.Join(dir, e.Name()), b, 0o600); err != nil {
			return err
		}
	}
	if _, err := importer.FromDir(ctx, s.st, dir); err != nil {
		return err
	}
	for _, a := range s.aps {
		if err := s.st.SetDeviceMode(ctx, a.mac, store.ModeManaged); err != nil {
			return err
		}
	}
	first := time.Now().Add(-60 * 24 * time.Hour).Unix()
	var leases []store.RouterLease
	for _, c := range s.clients {
		if err := s.st.PutClient(ctx, &store.Client{MAC: c.mac, Name: c.alias, Hostname: c.hostname, FirstSeen: first}); err != nil {
			return err
		}
		leases = append(leases, store.RouterLease{MAC: c.mac, Address: c.ip, HostName: c.hostname})
	}
	return s.st.ReplaceRouterLeases(ctx, leases)
}

// Backfill simulates [from, to) in steps, so charts have history.
func (s *Sim) Backfill(ctx context.Context, from, to time.Time, step time.Duration) error {
	for t := from; t.Before(to); t = t.Add(step) {
		if err := s.Step(ctx, t); err != nil {
			return err
		}
	}
	return nil
}

// Run keeps the APs "online", one inform each every interval, until ctx ends.
func (s *Sim) Run(ctx context.Context, every time.Duration) {
	tk := time.NewTicker(every)
	defer tk.Stop()
	for {
		if err := s.Step(ctx, time.Now()); err != nil && ctx.Err() == nil {
			fmt.Fprintln(os.Stderr, "demo:", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
		}
	}
}

// diurnal is 0.15 at night rising to 1 in the evening.
func diurnal(t time.Time) float64 {
	h := float64(t.Hour()) + float64(t.Minute())/60
	return 0.15 + 0.85*math.Pow(math.Max(0, math.Sin((h-7)/16*math.Pi)), 1.5)
}

// Step advances the simulation to t and sends one inform per AP.
func (s *Sim) Step(ctx context.Context, t time.Time) error {
	dt := 60.0
	if !s.last.IsZero() {
		dt = math.Max(1, t.Sub(s.last).Seconds())
	}
	s.last = t
	h := t.Hour()
	for _, c := range s.clients {
		want := !(c.sleeps && h >= 1 && h < 7)
		ap := c.home
		if c.roams && (h >= 18 || h < 1) {
			ap = 1 - c.home
		}
		reconnect := c.online && s.rng.Float64() < dt/(36*3600)
		if want && (!c.online || ap != c.ap || reconnect) {
			c.online, c.ap, c.assoc = true, ap, t
			c.tx, c.rx, c.pkts, c.retries, c.tries, c.dropped = 0, 0, 0, 0, 0, 0
			s.notif(ctx, t, c, "association", map[string]any{"ip_assign_type": "dhcp"})
		}
		if !want {
			c.online = false
			continue
		}
		load := c.activity * diurnal(t) * (0.5 + s.rng.Float64())
		tx := int64(load * dt)
		c.tx += tx
		c.rx += tx / 6
		p := tx/1200 + 1
		c.pkts += p
		retry := 0.04 + math.Max(0, float64(-c.signal-65))*0.02
		c.retries += int64(float64(p) * retry)
		c.tries += p + int64(float64(p)*retry)
		if c.signal < -78 {
			c.dropped += int64(float64(p) * 0.01)
		}
		switch {
		case c.flaky == "auth" && s.rng.Float64() < dt/(5*3600):
			s.notif(ctx, t, c, "failure", map[string]any{"auth_rssi": fmt.Sprint(c.signal - 3), "wpa_auth_failures": "1"})
		case c.flaky == "dns" && s.rng.Float64() < dt/(8*3600):
			s.notif(ctx, t, c, "dns timeout", map[string]any{"dns_timeouts": "2"})
		}
	}
	for i, a := range s.aps {
		b, err := json.Marshal(s.inform(t, i, a, dt))
		if err != nil {
			return err
		}
		if err := s.ctl.IngestAt(ctx, b, t); err != nil {
			return err
		}
	}
	return nil
}

func (s *Sim) vapFor(a *apSim, c *clientSim) *vapCfg {
	radio := map[string]string{"ng": "wifi0", "na": "wifi1", "6e": "wifi2"}[c.band]
	for i := range a.vaps {
		if a.vaps[i].essid == c.essid && a.vaps[i].radio == radio {
			return &a.vaps[i]
		}
	}
	return &a.vaps[0]
}

func (s *Sim) notif(ctx context.Context, t time.Time, c *clientSim, typ string, extra map[string]any) {
	a := s.aps[c.ap]
	n := map[string]any{"event_type": typ, "mac": c.mac, "vap": s.vapFor(a, c).name,
		"auth_utc": fmt.Sprintf("%.3f", float64(t.UnixMilli())/1000)}
	for k, v := range extra {
		n[k] = v
	}
	b, _ := json.Marshal(map[string]any{"mac": a.mac, "ip": a.ip, "model": "U7PROMAX", "version": "8.7.11.19419",
		"inform_as_notif": true, "notif_reason": "STA_ASSOC_TRACKER", "notif_payload": n})
	s.ctl.IngestAt(ctx, b, t)
}

func linkRate(band string, nss, signal int, be bool) int {
	max := map[string]float64{"ng": 143e3, "na": 1201e3, "6e": 2402e3}[band] * float64(nss) / 2
	if band == "ng" && nss == 1 {
		max = 86e3
	}
	if be {
		max *= 1.2
	}
	f := math.Min(1, math.Max(0.08, float64(signal+88)/36))
	return int(max * f)
}

func (s *Sim) inform(t time.Time, idx int, a *apSim, dt float64) map[string]any {
	ts := float64(t.Unix())
	stas := map[string][]map[string]any{}
	counts := map[string]int{}
	var load float64
	for _, c := range s.clients {
		if !c.online || c.ap != idx {
			continue
		}
		v := s.vapFor(a, c)
		sig := c.signal
		if c.ap != c.home {
			sig -= 4
		}
		sig += int(math.Round(3*math.Sin(ts/2200+float64(len(c.mac))) + s.rng.NormFloat64()))
		noise := -95
		for _, r := range a.radios {
			if r.name == v.radio {
				noise = r.noise
			}
		}
		rate := linkRate(c.band, c.nss, sig, c.be)
		sat := 100 - max(0, -sig-60)*3
		stas[v.name] = append(stas[v.name], map[string]any{
			"mac": c.mac, "hostname": c.hostname, "ip": c.ip, "signal": sig, "rssi": sig - noise, "noise": noise,
			"tx_rate": rate, "rx_rate": rate * 9 / 10, "tx_bytes": c.tx, "rx_bytes": c.rx, "tx_packets": c.pkts,
			"tx_retries": c.retries, "wifi_tx_attempts": c.tries, "wifi_tx_dropped": c.dropped,
			"uptime": int64(t.Sub(c.assoc).Seconds()), "nss": c.nss, "chwidth": map[string]int{"ng": 20, "na": 80, "6e": 160}[c.band],
			"is_11ax": c.ax, "is_11be": c.be, "is_mlo": c.mlo, "is_11r": c.band != "ng", "satisfaction": sat,
			"authorized": true, "vlan_id": map[bool]int{true: 101, false: 0}[c.essid == "HomeIoT"],
		})
		counts[v.radio]++
		load += c.activity * diurnal(t)
	}
	var vaps []map[string]any
	for _, v := range a.vaps {
		var r radioCfg
		for _, rr := range a.radios {
			if rr.name == v.radio {
				r = rr
			}
		}
		st := stas[v.name]
		if st == nil {
			st = []map[string]any{}
		}
		last, _ := strconv.ParseUint(a.mac[15:], 16, 8)
		bssid := fmt.Sprintf("9e:%s:%02x", a.mac[3:14], (int(last)+len(vaps)+1)&0xff)
		vaps = append(vaps, map[string]any{"name": v.name, "essid": v.essid, "bssid": bssid, "radio": r.band, "radio_name": r.name,
			"channel": r.channel, "bw": r.bw, "tx_power": r.txPower, "num_sta": len(st), "usage": "user", "up": true,
			"satisfaction": 96, "tx_packets": 0, "tx_retries": 0, "sta_table": st})
	}
	var radios []map[string]any
	for _, r := range a.radios {
		busy := r.cuBase + int(18*diurnal(t)*float64(counts[r.name])/4) + s.rng.IntN(4)
		interf := r.interf + s.rng.IntN(3)
		var scan []map[string]any
		for _, n := range neighbours {
			if n.band == r.band {
				scan = append(scan, map[string]any{"bssid": n.bssid, "essid": n.essid, "band": n.band, "channel": n.ch, "bw": n.bw,
					"signal": n.signal + s.rng.IntN(5) - 2 + idx*3, "security": "wpa2", "age": s.rng.IntN(90)})
			}
		}
		radios = append(radios, map[string]any{"name": r.name, "radio": r.band, "nss": 2, "max_txpower": 23,
			"athstats":   map[string]any{"cu_total": busy, "cu_self_tx": busy / 3, "cu_self_rx": busy / 6, "cu_interf": interf, "noise_floor": r.noise},
			"scan_table": scan, "spectrum_table": spectrum(r), "spectrum_table_time": int64(t.Sub(t.Truncate(6 * time.Hour)).Seconds())})
	}
	days := t.Sub(a.boot).Hours() / 24
	mem := math.Min(83, a.memStart+a.memPerDay*days) + s.rng.Float64()
	a.eth[0] += int64(load * dt * 1.1)
	a.eth[1] += int64(load * dt * 0.2)
	const memTotal = 1003520000
	return map[string]any{
		"mac": a.mac, "ip": a.ip, "model": "U7PROMAX", "model_display": "U7 Pro Max", "version": "8.7.11.19419",
		"hostname": a.hostname, "serial": "DEMO" + a.mac[12:14] + a.mac[15:], "uptime": int64(t.Sub(a.boot).Seconds()),
		"cfgversion": s.cfgVersion(a.mac), "state": 1, "time": t.Unix(), "satisfaction": 95,
		"inform_url":   "http://192.168.1.10:8080/inform",
		"sys_stats":    map[string]any{"mem_total": memTotal, "mem_used": int64(memTotal * mem / 100)},
		"system-stats": map[string]any{"cpu": fmt.Sprintf("%.1f", 3+9*diurnal(t)+s.rng.Float64()*3), "mem": fmt.Sprintf("%.1f", mem), "uptime": fmt.Sprint(int64(t.Sub(a.boot).Seconds()))},
		"if_table":     []map[string]any{{"name": "eth0", "up": true, "speed": 2500, "rx_bytes": a.eth[1], "tx_bytes": a.eth[0]}},
		"radio_table":  radios, "vap_table": vaps,
		"scan_radio_table": []map[string]any{{"name": "wifi3", "scan_table": []map[string]any{}}},
		"temperatures":     []map[string]any{{"name": "CPU", "value": 54 + 6*diurnal(t) + float64(idx)}},
	}
}

func (s *Sim) cfgVersion(mac string) string {
	if d, err := s.st.Device(context.Background(), mac); err == nil && d != nil {
		return d.CfgVersion
	}
	return ""
}

func spectrum(r radioCfg) []map[string]any {
	var chans []int
	width := 20
	switch r.band {
	case "ng":
		chans = []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13}
	case "na":
		chans, width = []int{36, 40, 44, 48, 52, 56, 60, 64, 100, 104, 108, 112, 116, 120, 124, 128, 132, 136, 140, 149, 153, 157, 161}, 20
	default:
		for c := 1; c <= 93; c += 4 {
			chans = append(chans, c)
		}
	}
	var out []map[string]any
	for _, c := range chans {
		u := (c*37+r.channel*11)%23 + 2
		if c == r.channel {
			u += 20
		}
		out = append(out, map[string]any{"channel": c, "width": width, "utilization": u, "interference": -96 + u/3})
	}
	return out
}
