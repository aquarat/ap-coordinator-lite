// Package web is ap-coordinator-lite's UI: server-rendered HTML, no JS build.
//
// Authentication is delegated to the reverse proxy: a forward-auth service
// (e.g. Authelia, Authentik or tinyauth in front of an OIDC provider) sets
// Remote-User / Remote-Groups after login and strips client-supplied copies. Because anything that can reach this port
// directly could forge them, the server also requires a shared secret header
// that only the proxy route adds (see docs/deploy.md).
package web

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/aquarat/ap-coordinator-lite/internal/controller"
	"github.com/aquarat/ap-coordinator-lite/internal/routeros"
	"github.com/aquarat/ap-coordinator-lite/internal/score"
	"github.com/aquarat/ap-coordinator-lite/internal/store"
	"github.com/aquarat/ap-coordinator-lite/internal/syslogd"
)

//go:embed templates/*.html static/*
var assets embed.FS

type Options struct {
	// ProxySecretHeader/ProxySecret: every request must carry this header
	// with this value (added by the Traefik route). Empty disables the check
	// (development only).
	ProxySecretHeader string
	ProxySecret       string
	// AllowedGroups: Remote-Groups must include one of these. Empty allows
	// any authenticated user.
	AllowedGroups []string
	// DevUser, if set, is used when no Remote-User header is present
	// (local development only; never set in production).
	DevUser string

	// Optional subsystems (nil when off).
	Syslog          *syslogd.Store
	SyslogStats     func() syslogd.Stats
	SyslogRetention time.Duration
	RouterStatus    func() routeros.Status
	// APIOnLAN describes where else the API is served (shown in Settings).
	APIOnLAN string
}

type ConfigPreviewer = controller.ConfigSource

type Server struct {
	st   *store.Store
	ctl  *controller.Controller
	cfg  ConfigPreviewer
	opts Options
	log  *slog.Logger
	tmpl map[string]*template.Template
	mux  *http.ServeMux
	api  *http.ServeMux
	// assetVer is a hash of static/: asset URLs carry it (?v=) so a new
	// deploy is never served a stale stylesheet from a browser or
	// CDN cache.
	assetVer string
}

func assetVersion() string {
	h := sha256.New()
	fs.WalkDir(assets, "static", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := fs.ReadFile(assets, p)
			h.Write([]byte(p))
			h.Write(b)
		}
		return nil
	})
	return hex.EncodeToString(h.Sum(nil))[:12]
}

func New(st *store.Store, ctl *controller.Controller, cfg ConfigPreviewer, opts Options, log *slog.Logger) (*Server, error) {
	s := &Server{st: st, ctl: ctl, cfg: cfg, opts: opts, log: log, tmpl: map[string]*template.Template{}, mux: http.NewServeMux(), assetVer: assetVersion()}
	funcs := template.FuncMap{
		"ago":          ago,
		"mbps":         func(kbps int) string { return fmt.Sprintf("%.0f", float64(kbps)/1000) },
		"bytes":        humanBytes,
		"band":         bandName,
		"scoreClass":   scoreClass,
		"sparkline":    sparkline,
		"dur":          func(sec int64) string { return (time.Duration(sec) * time.Second).String() },
		"ts":           func(ms int64) string { return time.UnixMilli(ms).Local().Format("02 Jan 15:04:05") },
		"json":         func(v any) string { b, _ := json.MarshalIndent(v, "", "  "); return string(b) },
		"lower":        strings.ToLower,
		"list":         func(v ...string) []string { return v },
		"days":         days,
		"uptime":       uptimeStr,
		"hourBars":     hourBars,
		"splitBar":     splitBar,
		"secs":         func(a, b time.Time) string { return b.Sub(a).Round(time.Second).String() },
		"spectrumBars": spectrumBars,
		"asset":        func(p string) string { return "/static/" + p + "?v=" + s.assetVer },
	}
	pages := []string{"overview", "device", "clients", "client", "events", "logs", "rf", "neighbors", "settings", "wlans", "wlan", "error"}
	for _, p := range pages {
		t, err := template.New("layout.html").Funcs(funcs).ParseFS(assets, "templates/layout.html", "templates/table.html", "templates/"+p+".html")
		if err != nil {
			return nil, fmt.Errorf("template %s: %w", p, err)
		}
		s.tmpl[p] = t
	}
	s.routes()
	s.api = s.apiRoutes()
	return s, nil
}

func (s *Server) routes() {
	static := http.FileServerFS(assets)
	s.mux.Handle("GET /static/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// private: the UI is behind SSO, so shared caches (a CDN) must not keep it.
		if r.URL.Query().Get("v") == s.assetVer {
			w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		static.ServeHTTP(w, r)
	}))
	s.mux.HandleFunc("GET /{$}", s.overview)
	s.mux.HandleFunc("GET /devices/{mac}", s.device)
	s.mux.HandleFunc("POST /devices/{mac}/mode", s.deviceMode)
	s.mux.HandleFunc("POST /devices/{mac}/settings", s.deviceSettings)
	s.mux.HandleFunc("GET /devices/{mac}/config", s.deviceConfig)
	s.mux.HandleFunc("POST /adopt/{mac}", s.adopt)
	s.mux.HandleFunc("GET /clients", s.clients)
	s.mux.HandleFunc("GET /clients/{mac}", s.client)
	s.mux.HandleFunc("POST /clients/{mac}", s.clientUpdate)
	s.mux.HandleFunc("GET /events", s.events)
	s.mux.HandleFunc("GET /logs", s.logs)
	s.mux.HandleFunc("GET /rf", s.rf)
	s.mux.HandleFunc("GET /rf/neighbors", s.neighbors)
	s.mux.HandleFunc("POST /rf/scan", s.rfScan)
	s.mux.HandleFunc("POST /rf/schedule", s.rfSchedule)
	s.mux.HandleFunc("GET /settings", s.settings)
	s.mux.HandleFunc("POST /settings/api-keys", s.createAPIKey)
	s.mux.HandleFunc("POST /settings/api-keys/{id}/revoke", s.revokeAPIKey)
	s.mux.Handle("/api/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			apiError(w, http.StatusMethodNotAllowed, "the API is read-only")
			return
		}
		s.api.ServeHTTP(w, r)
	}))
	s.mux.HandleFunc("GET /wlans", s.wlans)
	s.mux.HandleFunc("GET /wlans/{id}", s.wlan)
	s.mux.HandleFunc("POST /wlans/{id}", s.wlanUpdate)
	s.mux.HandleFunc("POST /settings/element-adopt", s.elementAdopt)
	s.mux.HandleFunc("POST /settings/memory", s.memWatch)
	s.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok\n")) })
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/healthz" {
		s.mux.ServeHTTP(w, r)
		return
	}
	// API clients authenticate with a key; the browser can use its session.
	if strings.HasPrefix(r.URL.Path, "/api/") && r.Header.Get("Authorization") != "" {
		s.APIHandler().ServeHTTP(w, r)
		return
	}
	if s.opts.ProxySecret != "" {
		got := r.Header.Get(s.opts.ProxySecretHeader)
		if subtle.ConstantTimeCompare([]byte(got), []byte(s.opts.ProxySecret)) != 1 {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
	}
	user := r.Header.Get("Remote-User")
	if user == "" {
		user = s.opts.DevUser
	}
	if user == "" {
		http.Error(w, "not authenticated (expected forward-auth)", http.StatusUnauthorized)
		return
	}
	if len(s.opts.AllowedGroups) > 0 {
		ok := false
		for _, g := range strings.Split(r.Header.Get("Remote-Groups"), ",") {
			for _, a := range s.opts.AllowedGroups {
				if strings.TrimSpace(g) == a {
					ok = true
				}
			}
		}
		if !ok && s.opts.DevUser == "" {
			http.Error(w, "forbidden: not in an allowed group", http.StatusForbidden)
			return
		}
	}
	// CSRF: state-changing requests must come from our own pages.
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
			http.Error(w, "cross-site request refused", http.StatusForbidden)
			return
		}
		if o := r.Header.Get("Origin"); o != "" {
			if u, err := url.Parse(o); err != nil || u.Host != r.Host {
				http.Error(w, "cross-origin request refused", http.StatusForbidden)
				return
			}
		}
	}
	r = r.WithContext(context.WithValue(r.Context(), userKey{}, user))
	w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self'; img-src 'self' data:; frame-ancestors 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	s.mux.ServeHTTP(w, r)
}

type userKey struct{}

func userOf(r *http.Request) string { u, _ := r.Context().Value(userKey{}).(string); return u }

func (s *Server) render(w http.ResponseWriter, r *http.Request, page string, data map[string]any) {
	if data == nil {
		data = map[string]any{}
	}
	data["User"] = userOf(r)
	data["Page"] = page
	data["UpstreamOK"] = s.ctl.UpstreamLastOK()
	data["HasUpstream"] = s.ctl.HasUpstream()
	t := s.tmpl[page]
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	if err := t.ExecuteTemplate(w, "layout.html", data); err != nil {
		s.log.Error("render", "page", page, "err", err)
	}
}

func (s *Server) fail(w http.ResponseWriter, r *http.Request, code int, err error) {
	s.log.Warn("web", "path", r.URL.Path, "err", err)
	w.WriteHeader(code)
	s.render(w, r, "error", map[string]any{"Error": err.Error(), "Code": code})
}

// ---- view models ----

type APView struct {
	*store.Device
	Inform  *controller.Inform
	Online  bool
	Score   int
	Clients int
	Radios  []RadioView
	Temp    int
	CPU     string
	Mem     string
}

type RadioView struct {
	Name     string   `json:"name"`
	Band     string   `json:"band"`
	Channel  int      `json:"channel"`
	BW       int      `json:"bw"`
	TxPower  int      `json:"tx_power"`
	NumSta   int      `json:"num_sta"`
	CUTotal  int      `json:"cu_total"`
	CUInterf int      `json:"cu_interf"`
	Noise    int      `json:"noise"`
	SSIDs    []string `json:"ssids"`
}

func parseInform(d *store.Device) *controller.Inform {
	if d.LastInform == "" {
		return nil
	}
	var inf controller.Inform
	if json.Unmarshal([]byte(d.LastInform), &inf) != nil {
		return nil
	}
	return &inf
}

func (s *Server) apView(d *store.Device) *APView {
	v := &APView{Device: d, Inform: parseInform(d), Score: s.ctl.APScore(d.MAC)}
	v.Online = time.Since(time.Unix(d.LastSeen, 0)) < 90*time.Second
	if v.Inform == nil {
		return v
	}
	rads := map[string]*RadioView{}
	for _, r := range v.Inform.RadioTable {
		rads[r.Name] = &RadioView{Name: r.Name, Band: r.Radio, CUTotal: r.AthStats.CUTotal, CUInterf: r.AthStats.CUInterf, Noise: r.AthStats.NoiseFloor}
	}
	for _, vap := range v.Inform.VapTable {
		rv := rads[vap.RadioName]
		if rv == nil || vap.Radio == "scan" {
			continue
		}
		rv.Channel, rv.BW, rv.TxPower = vap.Channel, vap.BW, vap.TxPower
		rv.NumSta += vap.NumSta
		v.Clients += vap.NumSta
		if !strings.HasPrefix(vap.ESSID, "element-") {
			rv.SSIDs = append(rv.SSIDs, vap.ESSID)
		}
	}
	for _, r := range v.Inform.RadioTable {
		v.Radios = append(v.Radios, *rads[r.Name])
	}
	for _, t := range v.Inform.Temperatures {
		if int(t.Value) > v.Temp {
			v.Temp = int(t.Value)
		}
	}
	if v.Inform.SystemStats != nil {
		v.CPU, v.Mem = string(v.Inform.SystemStats.CPU), string(v.Inform.SystemStats.Mem)
	}
	return v
}

type StationView struct {
	controller.Station
	APMAC, APName, ESSID, Band string
	Channel                    int
	Name                       string
	Score                      score.Result
	HasScore                   bool
	Worst                      *score.Component
}

// stations lists every associated client across all APs.
func (s *Server) stations(ctx context.Context, aps []*APView) ([]*StationView, error) {
	clients, err := s.st.Clients(ctx)
	if err != nil {
		return nil, err
	}
	names := map[string]*store.Client{}
	for _, c := range clients {
		names[c.MAC] = c
	}
	var out []*StationView
	for _, ap := range aps {
		if ap.Inform == nil || !ap.Online {
			continue
		}
		for _, vap := range ap.Inform.VapTable {
			for _, st := range vap.StaTable {
				sv := &StationView{Station: st, APMAC: ap.MAC, APName: ap.Name, ESSID: vap.ESSID, Band: vap.Radio, Channel: vap.Channel}
				sv.MAC = strings.ToLower(st.MAC)
				if c := names[sv.MAC]; c != nil {
					sv.Name = c.Name
				}
				if sv.Name == "" {
					sv.Name = st.Hostname
				}
				if sv.Name == "" {
					sv.Name = sv.MAC
				}
				sv.Score, sv.HasScore = s.ctl.ClientScore(sv.MAC)
				if sv.HasScore {
					sv.Worst = sv.Score.Worst()
				}
				out = append(out, sv)
			}
		}
	}
	return out, nil
}

func (s *Server) aps(ctx context.Context) ([]*APView, error) {
	devs, err := s.st.Devices(ctx)
	if err != nil {
		return nil, err
	}
	var out []*APView
	for _, d := range devs {
		out = append(out, s.apView(d))
	}
	return out, nil
}

// ---- handlers ----

func (s *Server) overview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	aps, err := s.aps(ctx)
	if err != nil {
		s.fail(w, r, 500, err)
		return
	}
	stas, err := s.stations(ctx, aps)
	if err != nil {
		s.fail(w, r, 500, err)
		return
	}
	var scores []int
	for _, st := range stas {
		if st.HasScore {
			scores = append(scores, st.Score.Score)
		}
	}
	sort.SliceStable(stas, func(i, j int) bool { return stas[i].Score.Score < stas[j].Score.Score })
	worst := stas
	if len(worst) > 5 {
		worst = worst[:5]
	}
	evs, _ := s.st.Events(ctx, "", time.Now().Add(-24*time.Hour).UnixMilli(), 15)
	bands := map[string]int{}
	for _, st := range stas {
		bands[st.Band]++
	}
	s.render(w, r, "overview", map[string]any{
		"APs": aps, "Stations": len(stas), "Worst": worst, "Events": evs, "Bands": bands,
		"SiteScore": score.Aggregate(scores, nil), "P10": score.Percentile(scores, 10),
		"Pending": s.ctl.PendingDevices(), "AdoptionEnabled": s.ctl.AdoptionEnabled(),
		"MemHigh": s.ctl.MemHigh(ctx),
	})
}

func (s *Server) device(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	d, err := s.st.Device(ctx, r.PathValue("mac"))
	if err != nil || d == nil {
		s.fail(w, r, 404, fmt.Errorf("no such device"))
		return
	}
	ap := s.apView(d)
	since := time.Now().Add(-24 * time.Hour).Unix()
	samples, _ := s.st.APSamples(ctx, d.MAC, since)
	rs, _ := s.st.RadioSamples(ctx, d.MAC, since)
	var scoreSeries, staSeries []float64
	for _, a := range samples {
		scoreSeries = append(scoreSeries, float64(a.Score))
		staSeries = append(staSeries, float64(a.NumSta))
	}
	cu := map[string][]float64{}
	for _, x := range rs {
		cu[x.Radio] = append(cu[x.Radio], float64(x.CUTotal))
	}
	stas, _ := s.stations(ctx, []*APView{ap})
	sort.Slice(stas, func(i, j int) bool { return stas[i].Name < stas[j].Name })
	// Memory: hourly averages over 7 days, and the watchdog's view.
	var memSeries []float64
	week, _ := s.st.APSamples(ctx, d.MAC, time.Now().Add(-7*24*time.Hour).Unix())
	var bucket int64 = -1
	var sum float64
	var n int
	for _, a := range week {
		if b := a.TS / 3600; b != bucket {
			if n > 0 {
				memSeries = append(memSeries, sum/float64(n))
			}
			bucket, sum, n = b, 0, 0
		}
		sum += a.Mem
		n++
	}
	if n > 0 {
		memSeries = append(memSeries, sum/float64(n))
	}
	var mem *controller.MemAPStatus
	if all, err := s.ctl.MemStatus(ctx, time.Now()); err == nil {
		for i := range all {
			if all[i].MAC == d.MAC {
				mem = &all[i]
			}
		}
	}
	s.render(w, r, "device", map[string]any{
		"AP": ap, "ScoreSeries": scoreSeries, "StaSeries": staSeries, "CU": cu, "Stations": stas,
		"RadioSettings": radioSettings(d), "LED": d.Doc.String("led_override"),
		"MemSeries": memSeries, "Mem": mem, "MemWatch": s.ctl.MemWatchGet(ctx),
	})
}

func (s *Server) deviceMode(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	mac := r.PathValue("mac")
	mode := r.FormValue("mode")
	if mode == store.ModeManaged && r.FormValue("confirm") != strings.ToLower(mac) {
		s.fail(w, r, 400, fmt.Errorf("to switch to managed, type the AP's MAC address to confirm"))
		return
	}
	if err := s.st.SetDeviceMode(ctx, mac, mode); err != nil {
		s.fail(w, r, 400, err)
		return
	}
	s.st.Audit(ctx, userOf(r), "device mode", mac+" -> "+mode)
	http.Redirect(w, r, "/devices/"+mac, http.StatusSeeOther)
}

// deviceConfig shows the system_cfg we would push, next to a diff against
// what the AP reported it is running (when we have it).
func (s *Server) deviceConfig(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	d, err := s.st.Device(ctx, r.PathValue("mac"))
	if err != nil || d == nil {
		s.fail(w, r, 404, fmt.Errorf("no such device"))
		return
	}
	if s.cfg == nil {
		s.fail(w, r, 501, fmt.Errorf("config generation not available"))
		return
	}
	// Preview only: render with the stored cfgversion, never allocate a new one.
	p, err := s.cfg.Render(ctx, d, d.CfgVersion)
	if err != nil {
		s.fail(w, r, 500, err)
		return
	}
	state := "unchanged since cfgversion was issued"
	if controller.ContentHash(p) != d.CfgHash {
		state = "CHANGED: a managed AP would get a new cfgversion and be provisioned"
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	fmt.Fprintf(w, "# ap-coordinator-lite generated config for %s (%s)\n# stored cfgversion %q, device reports %q; content %s\n# secrets are included: this page is owner-only\n\n## mgmt_cfg\n%s\n## blocked_sta\n%s\n\n## system_cfg\n%s",
		d.Name, d.MAC, d.CfgVersion, d.ReportedCfgVersion, state, p.MgmtCfg, p.BlockedSta, p.SystemCfg)
}

// adopt starts the EXPERIMENTAL adoption of a pending device.
func (s *Server) adopt(w http.ResponseWriter, r *http.Request) {
	mac := r.PathValue("mac")
	if r.FormValue("confirm") != "adopt" {
		s.fail(w, r, 400, fmt.Errorf("type \"adopt\" to confirm"))
		return
	}
	if err := s.ctl.StartAdoption(r.Context(), mac); err != nil {
		s.fail(w, r, 400, err)
		return
	}
	s.st.Audit(r.Context(), userOf(r), "adopt (experimental)", mac)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) client(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	mac := strings.ToLower(r.PathValue("mac"))
	c, err := s.st.Client(ctx, mac)
	if err != nil {
		s.fail(w, r, 500, err)
		return
	}
	if c == nil {
		c = &store.Client{MAC: mac}
	}
	aps, _ := s.aps(ctx)
	stas, _ := s.stations(ctx, aps)
	var live *StationView
	for _, st := range stas {
		if st.MAC == mac {
			live = st
		}
	}
	samples, _ := s.st.ClientSamples(ctx, mac, time.Now().Add(-24*time.Hour).Unix())
	var sig, sc, rate []float64
	for _, x := range samples {
		sig = append(sig, float64(x.Signal))
		sc = append(sc, float64(x.Score))
		rate = append(rate, float64(x.TxRate)/1000)
	}
	evs, _ := s.st.Events(ctx, mac, time.Now().Add(-7*24*time.Hour).UnixMilli(), 100)
	leases, _ := s.st.RouterLeases(ctx)
	var unenforced []string
	for _, a := range aps {
		if a.Mode != store.ModeManaged {
			unenforced = append(unenforced, a.Name)
		}
	}
	data := map[string]any{
		"Client": c, "Live": live, "APs": aps, "Signal": sig, "ScoreSeries": sc, "Rate": rate, "Events": evs,
		"Unenforced": unenforced,
	}
	if l := leases[mac]; l != nil {
		data["Lease"] = l
	}
	s.render(w, r, "client", data)
}

func (s *Server) clientUpdate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	mac := strings.ToLower(r.PathValue("mac"))
	c, err := s.st.Client(ctx, mac)
	if err != nil {
		s.fail(w, r, 500, err)
		return
	}
	if c == nil {
		c = &store.Client{MAC: mac, FirstSeen: time.Now().Unix()}
	}
	c.Name = strings.TrimSpace(r.FormValue("name"))
	c.Note = strings.TrimSpace(r.FormValue("note"))
	c.FixedAPMAC = strings.ToLower(r.FormValue("fixed_ap_mac"))
	c.Blocked = r.FormValue("blocked") == "on"
	if err := s.st.PutClient(ctx, c); err != nil {
		s.fail(w, r, 500, err)
		return
	}
	s.st.Audit(ctx, userOf(r), "client update", fmt.Sprintf("%s name=%q fixed_ap=%s blocked=%v", mac, c.Name, c.FixedAPMAC, c.Blocked))
	http.Redirect(w, r, "/clients/"+mac, http.StatusSeeOther)
}

// ---- helpers ----

// days formats a retention period: "14 days", "36h".
func days(d time.Duration) string {
	if d >= 48*time.Hour && d%(24*time.Hour) == 0 {
		return fmt.Sprintf("%d days", int(d.Hours()/24))
	}
	return d.String()
}

// uptimeStr formats seconds as "65 d 3 h", "5 h 12 min" or "4 min".
func uptimeStr(sec int64) string {
	d := time.Duration(sec) * time.Second
	switch {
	case sec <= 0:
		return "–"
	case d >= 48*time.Hour:
		return fmt.Sprintf("%d d %d h", int(d.Hours())/24, int(d.Hours())%24)
	case d >= time.Hour:
		return fmt.Sprintf("%d h %d min", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%d min", int(d.Minutes()))
}

func ago(unix int64) string {
	if unix == 0 {
		return "never"
	}
	d := time.Since(time.Unix(unix, 0))
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds ago", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
	return fmt.Sprintf("%dd ago", int(d.Hours()/24))
}

func humanBytes(b int64) string {
	f := float64(b)
	for _, u := range []string{"B", "kB", "MB", "GB", "TB"} {
		if f < 1000 {
			return fmt.Sprintf("%.1f %s", f, u)
		}
		f /= 1000
	}
	return fmt.Sprintf("%.1f PB", f)
}

func bandName(r string) string {
	switch r {
	case "ng":
		return "2.4 GHz"
	case "na":
		return "5 GHz"
	case "6e":
		return "6 GHz"
	}
	return r
}

func scoreClass(s int) string {
	switch {
	case s < 0:
		return "s-none"
	case s >= 80:
		return "s-good"
	case s >= 60:
		return "s-fair"
	}
	return "s-poor"
}

// sparkline renders a series as an inline SVG polyline.
func sparkline(vals []float64) template.HTML {
	const w, h = 300.0, 48.0
	if len(vals) < 2 {
		return template.HTML(`<span class="muted">not enough data yet</span>`)
	}
	lo, hi := math.Inf(1), math.Inf(-1)
	for _, v := range vals {
		lo, hi = math.Min(lo, v), math.Max(hi, v)
	}
	if hi == lo {
		hi = lo + 1
	}
	var pts strings.Builder
	for i, v := range vals {
		x := float64(i) / float64(len(vals)-1) * w
		y := h - (v-lo)/(hi-lo)*(h-4) - 2
		fmt.Fprintf(&pts, "%.1f,%.1f ", x, y)
	}
	return template.HTML(fmt.Sprintf(
		`<svg class="spark" viewBox="0 0 %.0f %.0f" preserveAspectRatio="none" role="img" aria-label="trend from %.0f to %.0f"><polyline points="%s"/></svg><span class="spark-range">%.0f – %.0f</span>`,
		w, h, vals[0], vals[len(vals)-1], strings.TrimSpace(pts.String()), lo, hi))
}
