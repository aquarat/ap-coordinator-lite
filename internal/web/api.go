package web

// Read-only JSON API, /api/v1. Authentication: "Authorization: Bearer
// apc_..." with a key made on the Settings page, or (through the UI route
// only) the browser's forward-auth session. Served on the UI port behind
// Traefik and on the LAN inform port (:8080, keys only). See docs/api.md.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/aquarat/ap-coordinator-lite/internal/store"
	"github.com/aquarat/ap-coordinator-lite/internal/syslogd"
)

type apiKeyCtx struct{}

func (s *Server) apiRoutes() *http.ServeMux {
	m := http.NewServeMux()
	m.HandleFunc("GET /api/v1/{$}", s.apiIndex)
	m.HandleFunc("GET /api/v1/status", s.apiStatus)
	m.HandleFunc("GET /api/v1/devices", s.apiDevices)
	m.HandleFunc("GET /api/v1/devices/{mac}", s.apiDevice)
	m.HandleFunc("GET /api/v1/devices/{mac}/samples", s.apiDeviceSamples)
	m.HandleFunc("GET /api/v1/clients", s.apiClients)
	m.HandleFunc("GET /api/v1/clients/{mac}", s.apiClient)
	m.HandleFunc("GET /api/v1/clients/{mac}/samples", s.apiClientSamples)
	m.HandleFunc("GET /api/v1/events", s.apiEvents)
	m.HandleFunc("GET /api/v1/logs", s.apiLogs)
	m.HandleFunc("GET /api/v1/wlans", s.apiWLANs)
	m.HandleFunc("GET /api/v1/networks", s.apiNetworks)
	m.HandleFunc("GET /api/v1/router/leases", s.apiLeases)
	m.HandleFunc("GET /api/v1/audit", s.apiAudit)
	m.HandleFunc("GET /api/v1/memory", s.apiMemory)
	m.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		apiError(w, http.StatusNotFound, "no such endpoint (GET /api/v1/ lists them)")
	})
	return m
}

// apiAuth checks a bearer key. It returns false (having answered) on failure.
func (s *Server) apiAuth(w http.ResponseWriter, r *http.Request) (*store.APIKey, bool) {
	h := r.Header.Get("Authorization")
	tok, ok := strings.CutPrefix(h, "Bearer ")
	if !ok {
		w.Header().Set("WWW-Authenticate", `Bearer realm="ap-coordinator-lite"`)
		apiError(w, http.StatusUnauthorized, "missing API key (Authorization: Bearer apc_...)")
		return nil, false
	}
	k, err := s.st.AuthenticateAPIKey(r.Context(), strings.TrimSpace(tok))
	if err != nil {
		apiError(w, http.StatusInternalServerError, err.Error())
		return nil, false
	}
	if k == nil {
		apiError(w, http.StatusUnauthorized, "unknown or revoked API key")
		return nil, false
	}
	return k, true
}

// APIHandler serves the API with key authentication only (the LAN listener).
func (s *Server) APIHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			apiError(w, http.StatusMethodNotAllowed, "the API is read-only")
			return
		}
		k, ok := s.apiAuth(w, r)
		if !ok {
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), userKey{}, "apikey:"+k.Name))
		s.api.ServeHTTP(w, r)
	})
}

func apiError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]any{"error": msg})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.Encode(v)
}

// timeParam accepts unix seconds, RFC 3339, or a duration back from now
// ("90m", "24h", "7d"). Returns def when absent.
func timeParam(r *http.Request, name string, def time.Time) (time.Time, error) {
	v := strings.TrimSpace(r.URL.Query().Get(name))
	if v == "" {
		return def, nil
	}
	if n, err := strconv.ParseInt(v, 10, 64); err == nil {
		if n > 1e12 {
			return time.UnixMilli(n), nil
		}
		return time.Unix(n, 0), nil
	}
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return t, nil
	}
	if d, ok := parseDur(v); ok {
		return time.Now().Add(-time.Duration(d) * time.Second), nil
	}
	if d, err := time.ParseDuration(v); err == nil {
		return time.Now().Add(-d), nil
	}
	return def, fmt.Errorf("%s: want unix seconds, RFC 3339 or a duration like 24h / 7d", name)
}

func intParam(r *http.Request, name string, def, max int) int {
	n, err := strconv.Atoi(r.URL.Query().Get(name))
	if err != nil || n <= 0 {
		return def
	}
	if n > max {
		return max
	}
	return n
}

var secretField = regexp.MustCompile(`(?i)(key|pass|secret|psk|token)`)

// redact drops secret-looking fields from a document (recursively).
func redact(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, val := range x {
			if secretField.MatchString(k) && k != "hash_id" {
				if s, ok := val.(string); ok && s != "" {
					out[k] = "<redacted>"
				}
				continue
			}
			out[k] = redact(val)
		}
		return out
	case store.Doc:
		return redact(map[string]any(x))
	case []any:
		out := make([]any, len(x))
		for i := range x {
			out[i] = redact(x[i])
		}
		return out
	}
	return v
}

// ---- endpoints ----

func (s *Server) apiIndex(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{
		"api": "ap-coordinator-lite v1 (read-only)", "docs": "docs/api.md in the ap-coordinator-lite repo",
		"time_params": "since/until: unix seconds, RFC 3339, or a duration back from now (24h, 7d)",
		"endpoints": []string{
			"GET /api/v1/status", "GET /api/v1/devices", "GET /api/v1/devices/{mac}", "GET /api/v1/devices/{mac}/samples?since=",
			"GET /api/v1/clients?offline=hide|1d|7d|30d|all&blocked=show|hide|only&q=", "GET /api/v1/clients/{mac}",
			"GET /api/v1/clients/{mac}/samples?since=&until=",
			"GET /api/v1/events?since=&until=&type=&client=&ap=&essid=&q=&limit=&offset=",
			"GET /api/v1/logs?since=&until=&client=&host=&program=&min_level=0-7&q=&limit=&offset=",
			"GET /api/v1/wlans", "GET /api/v1/networks", "GET /api/v1/router/leases", "GET /api/v1/audit?limit=", "GET /api/v1/memory",
		},
	})
}

type apiDevice struct {
	MAC                string      `json:"mac"`
	Name               string      `json:"name"`
	Model              string      `json:"model"`
	Mode               string      `json:"mode"`
	IP                 string      `json:"ip"`
	Version            string      `json:"version"`
	Online             bool        `json:"online"`
	LastSeen           int64       `json:"last_seen"`
	CfgVersion         string      `json:"cfgversion"`
	ReportedCfgVersion string      `json:"reported_cfgversion"`
	InSync             bool        `json:"config_in_sync"`
	Clients            int         `json:"clients"`
	Score              int         `json:"score"`
	CPU                string      `json:"cpu,omitempty"`
	Mem                string      `json:"mem,omitempty"`
	TempMax            int         `json:"temp_max,omitempty"`
	Radios             []RadioView `json:"radios"`
}

func toAPIDevice(v *APView) apiDevice {
	return apiDevice{MAC: v.MAC, Name: v.Name, Model: v.Model, Mode: v.Mode, IP: v.IP, Version: v.Version, Online: v.Online,
		LastSeen: v.LastSeen, CfgVersion: v.CfgVersion, ReportedCfgVersion: v.ReportedCfgVersion,
		InSync: v.CfgVersion != "" && v.CfgVersion == v.ReportedCfgVersion, Clients: v.Clients, Score: v.Score,
		CPU: v.CPU, Mem: v.Mem, TempMax: v.Temp, Radios: v.Radios}
}

func (s *Server) apiStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	aps, err := s.aps(ctx)
	if err != nil {
		apiError(w, 500, err.Error())
		return
	}
	rows, _ := s.clientRows(ctx)
	online, blocked := 0, 0
	for _, c := range rows {
		if c.Status == "online" {
			online++
		}
		if c.Blocked {
			blocked++
		}
	}
	var devs []apiDevice
	for _, a := range aps {
		devs = append(devs, toAPIDevice(a))
	}
	out := map[string]any{"time": time.Now().UTC(), "devices": devs, "clients_online": online, "clients_known": len(rows),
		"clients_blocked": blocked, "upstream_last_ok": s.ctl.UpstreamLastOK()}
	if s.opts.SyslogStats != nil {
		out["syslog"] = s.opts.SyslogStats()
	}
	if s.opts.RouterStatus != nil {
		out["router"] = s.opts.RouterStatus()
	}
	writeJSON(w, 200, out)
}

func (s *Server) apiDevices(w http.ResponseWriter, r *http.Request) {
	aps, err := s.aps(r.Context())
	if err != nil {
		apiError(w, 500, err.Error())
		return
	}
	out := []apiDevice{}
	for _, a := range aps {
		out = append(out, toAPIDevice(a))
	}
	writeJSON(w, 200, out)
}

func (s *Server) apiDevice(w http.ResponseWriter, r *http.Request) {
	d, err := s.st.Device(r.Context(), r.PathValue("mac"))
	if err != nil || d == nil {
		apiError(w, 404, "no such device")
		return
	}
	v := s.apView(d)
	out := map[string]any{"device": toAPIDevice(v), "doc": redact(d.Doc)}
	if r.URL.Query().Get("inform") == "1" && d.LastInform != "" {
		var inf map[string]any
		if json.Unmarshal([]byte(d.LastInform), &inf) == nil {
			out["last_inform"] = redact(inf)
		}
	}
	writeJSON(w, 200, out)
}

func (s *Server) apiDeviceSamples(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	since, err := timeParam(r, "since", time.Now().Add(-24*time.Hour))
	if err != nil {
		apiError(w, 400, err.Error())
		return
	}
	mac := strings.ToLower(r.PathValue("mac"))
	aps, err1 := s.st.APSamples(ctx, mac, since.Unix())
	rs, err2 := s.st.RadioSamples(ctx, mac, since.Unix())
	if err1 != nil || err2 != nil {
		apiError(w, 500, fmt.Sprint(err1, err2))
		return
	}
	writeJSON(w, 200, map[string]any{"ap": aps, "radios": rs})
}

func (s *Server) apiClients(w http.ResponseWriter, r *http.Request) {
	rows, err := s.clientRows(r.Context())
	if err != nil {
		apiError(w, 500, err.Error())
		return
	}
	qv := r.URL.Query()
	opts := map[string]string{"offline": qv.Get("offline"), "blocked": qv.Get("blocked")}
	q := strings.ToLower(qv.Get("q"))
	now := time.Now()
	out := []*ClientRow{}
	for _, c := range rows {
		if !visibleClient(c, opts, now) {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(strings.Join([]string{c.MAC, c.Name, c.Hostname, c.IP, c.RouterComment, c.RouterHost, c.Note}, " ")), q) {
			continue
		}
		out = append(out, c)
	}
	writeJSON(w, 200, out)
}

func (s *Server) apiClient(w http.ResponseWriter, r *http.Request) {
	mac := strings.ToLower(r.PathValue("mac"))
	rows, err := s.clientRows(r.Context())
	if err != nil {
		apiError(w, 500, err.Error())
		return
	}
	for _, c := range rows {
		if c.MAC == mac {
			out := map[string]any{"client": c}
			if c.live != nil && c.live.HasScore {
				out["score"] = c.live.Score
			}
			writeJSON(w, 200, out)
			return
		}
	}
	apiError(w, 404, "no such client")
}

func (s *Server) apiClientSamples(w http.ResponseWriter, r *http.Request) {
	since, err := timeParam(r, "since", time.Now().Add(-24*time.Hour))
	if err != nil {
		apiError(w, 400, err.Error())
		return
	}
	until, err := timeParam(r, "until", time.Time{})
	if err != nil {
		apiError(w, 400, err.Error())
		return
	}
	xs, err := s.st.ClientSamples(r.Context(), r.PathValue("mac"), since.Unix())
	if err != nil {
		apiError(w, 500, err.Error())
		return
	}
	out := []*store.ClientSample{}
	for _, x := range xs {
		if until.IsZero() || x.TS < until.Unix() {
			out = append(out, x)
		}
	}
	writeJSON(w, 200, out)
}

type apiEvent struct {
	ID        int64     `json:"id"`
	Time      time.Time `json:"time"`
	Type      string    `json:"type"`
	ClientMAC string    `json:"client_mac,omitempty"`
	Client    string    `json:"client,omitempty"`
	APMAC     string    `json:"ap_mac"`
	AP        string    `json:"ap"`
	ESSID     string    `json:"essid,omitempty"`
	VAP       string    `json:"vap,omitempty"`
	Band      string    `json:"band,omitempty"`
	Detail    store.Doc `json:"detail"`
}

func (s *Server) apiEvents(w http.ResponseWriter, r *http.Request) {
	since, err := timeParam(r, "since", time.Now().Add(-24*time.Hour))
	if err != nil {
		apiError(w, 400, err.Error())
		return
	}
	until, err := timeParam(r, "until", time.Time{})
	if err != nil {
		apiError(w, 400, err.Error())
		return
	}
	qv := r.URL.Query()
	st := TableState{Sort: "time", Desc: qv.Get("order") != "asc", Q: qv.Get("q"), ShowFilters: true, Filters: map[string]string{}}
	for param, col := range map[string]string{"type": "type", "client": "client_mac", "ap": "ap", "essid": "essid"} {
		if v := qv.Get(param); v != "" {
			st.Filters[col] = "=" + strings.ToLower(v)
		}
	}
	var untilMS int64
	if !until.IsZero() {
		untilMS = until.UnixMilli()
	}
	evs, names, total, err := s.queryEvents(r.Context(), eventQuery{Since: since.UnixMilli(), Until: untilMS, State: st,
		Limit: intParam(r, "limit", 500, 10000), Offset: intParam(r, "offset", 0, 1<<30)})
	if err != nil {
		apiError(w, 500, err.Error())
		return
	}
	out := []apiEvent{}
	for i, e := range evs {
		out = append(out, apiEvent{ID: e.ID, Time: time.UnixMilli(e.TS).UTC(), Type: e.Type, ClientMAC: e.ClientMAC,
			Client: names[i]["client"], APMAC: e.APMAC, AP: names[i]["ap"], ESSID: e.ESSID, VAP: e.VAP, Band: names[i]["band"], Detail: e.Detail})
	}
	writeJSON(w, 200, map[string]any{"total": total, "events": out})
}

type apiLog struct {
	Time      time.Time `json:"time"`
	APMAC     string    `json:"ap_mac"`
	Host      string    `json:"host"`
	Level     string    `json:"level"`
	Severity  int       `json:"severity"`
	Facility  string    `json:"facility"`
	Program   string    `json:"program,omitempty"`
	PID       int       `json:"pid,omitempty"`
	ClientMAC string    `json:"client_mac,omitempty"`
	Msg       string    `json:"msg"`
}

func (s *Server) apiLogs(w http.ResponseWriter, r *http.Request) {
	if s.opts.Syslog == nil {
		apiError(w, 404, "syslog receiver is off")
		return
	}
	since, err := timeParam(r, "since", time.Now().Add(-time.Hour))
	if err != nil {
		apiError(w, 400, err.Error())
		return
	}
	until, err := timeParam(r, "until", time.Time{})
	if err != nil {
		apiError(w, 400, err.Error())
		return
	}
	qv := r.URL.Query()
	where, args := " WHERE ts >= ?", []any{since.UnixMilli()}
	if !until.IsZero() {
		where += " AND ts < ?"
		args = append(args, until.UnixMilli())
	}
	for param, col := range map[string]string{"client": "client_mac", "host": "host", "program": "program", "ap": "ap_mac"} {
		if v := qv.Get(param); v != "" {
			where += " AND LOWER(" + col + ") = ?"
			args = append(args, strings.ToLower(v))
		}
	}
	if v, err := strconv.Atoi(qv.Get("min_level")); err == nil {
		where += " AND severity >= 0 AND severity <= ?"
		args = append(args, v)
	}
	if q := qv.Get("q"); q != "" {
		where += ` AND LOWER(msg) LIKE ? ESCAPE '\'`
		args = append(args, "%"+likeEscape(strings.ToLower(q))+"%")
	}
	order := "DESC"
	if qv.Get("order") == "asc" {
		order = "ASC"
	}
	db := s.opts.Syslog.R
	var total int
	if err := db.QueryRowContext(r.Context(), `SELECT count(*) FROM logs`+where, args...).Scan(&total); err != nil {
		apiError(w, 500, err.Error())
		return
	}
	rows, err := db.QueryContext(r.Context(), `SELECT ts, ap_mac, host, severity, facility, program, pid, client_mac, msg FROM logs`+
		where+" ORDER BY ts "+order+", id "+order+" LIMIT ? OFFSET ?", append(args, intParam(r, "limit", 1000, 20000), intParam(r, "offset", 0, 1<<30))...)
	if err != nil {
		apiError(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []apiLog{}
	for rows.Next() {
		var l apiLog
		var ts int64
		var fac int
		if err := rows.Scan(&ts, &l.APMAC, &l.Host, &l.Severity, &fac, &l.Program, &l.PID, &l.ClientMAC, &l.Msg); err != nil {
			apiError(w, 500, err.Error())
			return
		}
		l.Time, l.Level, l.Facility = time.UnixMilli(ts).UTC(), syslogd.SeverityName(l.Severity), syslogd.FacilityName(fac)
		out = append(out, l)
	}
	writeJSON(w, 200, map[string]any{"total": total, "logs": out})
}

func (s *Server) apiObjects(w http.ResponseWriter, r *http.Request, list func(context.Context) ([]store.Object, error)) {
	objs, err := list(r.Context())
	if err != nil {
		apiError(w, 500, err.Error())
		return
	}
	out := []any{}
	for _, o := range objs {
		out = append(out, redact(o.Doc))
	}
	writeJSON(w, 200, out)
}

func (s *Server) apiWLANs(w http.ResponseWriter, r *http.Request) { s.apiObjects(w, r, s.st.WLANs) }
func (s *Server) apiNetworks(w http.ResponseWriter, r *http.Request) {
	s.apiObjects(w, r, s.st.Networks)
}

func (s *Server) apiLeases(w http.ResponseWriter, r *http.Request) {
	ls, err := s.st.RouterLeases(r.Context())
	if err != nil {
		apiError(w, 500, err.Error())
		return
	}
	out := []*store.RouterLease{}
	for _, l := range ls {
		out = append(out, l)
	}
	writeJSON(w, 200, out)
}

func (s *Server) apiAudit(w http.ResponseWriter, r *http.Request) {
	a, err := s.st.AuditLog(r.Context(), intParam(r, "limit", 100, 5000))
	if err != nil {
		apiError(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, a)
}

// apiMemory: the AP memory watchdog's settings and each AP's memory trend.
func (s *Server) apiMemory(w http.ResponseWriter, r *http.Request) {
	st, err := s.ctl.MemStatus(r.Context(), time.Now())
	if err != nil {
		apiError(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"watchdog": s.ctl.MemWatchGet(r.Context()), "aps": st})
}
