package web

import (
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aquarat/ap-coordinator-lite/internal/store"
	"github.com/aquarat/ap-coordinator-lite/internal/syslogd"
)

var rangeChoices = [][2]string{{"1h", "1 hour"}, {"24h", "24 hours"}, {"7d", "7 days"}, {"30d", "30 days"}, {"90d", "90 days"}}

func rangeDur(s string) time.Duration {
	if d, ok := parseDur(s); ok {
		return time.Duration(d) * time.Second
	}
	return 24 * time.Hour
}

// Radio interface names on the U7 Pro Max: wifi0 2.4 GHz, wifi1 5 GHz,
// wifi2 6 GHz (verified 2026-11-05 from the APs' VAP/SSID layout).
const vapBandSQL = `CASE substr(e.vap,1,5) WHEN 'wifi0' THEN '2.4 GHz' WHEN 'wifi1' THEN '5 GHz' WHEN 'wifi2' THEN '6 GHz' ELSE '' END`

var eventsDef = &TableDef{
	Page: "events", Path: "/events", DefaultSort: "time", DefaultDesc: true, PageSize: 200,
	Cols: []Col{
		{Key: "time", Label: "Time", Kind: KTime, TimeUnit: 1000, Default: true, Class: "nowrap", SQL: "e.ts"},
		{Key: "type", Label: "Type", Default: true, Class: "nowrap", SQL: "e.type"},
		{Key: "client", Label: "Client", Title: "Alias, else router comment, else hostname", Default: true,
			SQL: clientNameSQL, FilterExpr: clientNameSQL, FilterWrap: clientWrap},
		{Key: "client_mac", Label: "Client MAC", Default: true, Class: "mono nowrap", SQL: "e.client_mac"},
		{Key: "hostname", Label: "Hostname", SQL: hostnameSQL, FilterExpr: hostnameSQL, FilterWrap: clientWrap},
		{Key: "ap", Label: "AP", Default: true, Class: "nowrap", SQL: "COALESCE(d.name, e.ap_mac)",
			FilterExpr: "d.name", FilterWrap: "e.ap_mac IN (SELECT d.mac FROM devices d WHERE %s)"},
		{Key: "essid", Label: "SSID", Default: true, Class: "nowrap", SQL: "e.essid"},
		{Key: "band", Label: "Band", Default: true, Class: "nowrap", SQL: vapBandSQL},
		{Key: "vap", Label: "Interface", Class: "mono", SQL: "e.vap"},
		{Key: "rssi", Label: "RSSI", Title: "Signal at authentication, dBm (failures)", Kind: KNum, Class: "num",
			SQL: "CAST(NULLIF(json_extract(e.detail,'$.auth_rssi'),'') AS INTEGER)"},
		{Key: "detail", Label: "Detail", Title: "Not covered by the search box; use its column filter", Default: true, Class: "small muted", SQL: "e.detail", NoSearch: true},
	},
	Options: []Option{{Key: "range", Label: "Period", Default: "24h", Choices: rangeChoices}},
}

const (
	clientNameSQL = "COALESCE(NULLIF(c.name,''), NULLIF(rl.comment,''), NULLIF(c.hostname,''), NULLIF(rl.host_name,''), '')"
	hostnameSQL   = "COALESCE(NULLIF(c.hostname,''), rl.host_name, '')"
	clientWrap    = "e.client_mac IN (SELECT c.mac FROM clients c LEFT JOIN router_leases rl ON rl.mac = c.mac WHERE %s)"
)

// eventsCount needs no joins: filters on joined columns use subqueries.
const eventsCount = ` FROM events e WHERE e.ts >= ?`

const eventsFrom = ` FROM events e
	LEFT JOIN clients c ON c.mac = e.client_mac
	LEFT JOIN router_leases rl ON rl.mac = e.client_mac
	LEFT JOIN devices d ON d.mac = e.ap_mac
	WHERE e.ts >= ?`

func typeCell(t string) Cell {
	switch t {
	case "failure", "dns timeout", "soft failure":
		return Cell{Text: t, HTML: template.HTML(`<span class="bad">` + template.HTMLEscapeString(t) + `</span>`)}
	}
	return textCell(t)
}

// eventDetail is the one-line summary of an event's detail document.
func eventDetail(d store.Doc) string {
	var p []string
	add := func(k, label string) {
		if v := fmt.Sprint(d[k]); d[k] != nil && v != "" && v != "0" {
			p = append(p, fmt.Sprintf(label, v))
		}
	}
	add("auth_rssi", "rssi %s")
	add("wpa_auth_failures", "%s WPA failures")
	add("dns_timeouts", "%s DNS timeouts")
	add("ip_assign_type", "%s")
	add("sta_dc_reason", "disconnect reason %s")
	add("auth_failures", "%s auth failures")
	add("assoc_failures", "%s assoc failures")
	return strings.Join(p, " · ")
}

type eventQuery struct {
	Since, Until int64 // unix ms; Until 0 = now
	State        TableState
	Limit        int
	Offset       int
}

// queryEvents runs the events table query (also used by the API).
func (s *Server) queryEvents(ctx context.Context, q eventQuery) ([]*store.Event, []map[string]string, int, error) {
	where, args := eventsDef.sqlWhere(q.State, time.Now())
	args = append([]any{q.Since}, args...)
	if q.Until > 0 {
		where += " AND e.ts < ?"
		args = append(args, q.Until)
	}
	db := s.st.Reader()
	sel := `SELECT e.id, e.ts, e.ap_mac, e.client_mac, e.type, e.vap, e.essid, e.detail`
	extra := []string{"client", "hostname", "ap", "band"}
	for _, k := range extra {
		sel += ", " + eventsDef.col(k).SQL
	}
	rows, err := db.QueryContext(ctx, sel+eventsFrom+where+eventsDef.sqlOrder(q.State)+", e.id DESC LIMIT ? OFFSET ?",
		append(args, q.Limit, q.Offset)...)
	if err != nil {
		return nil, nil, 0, err
	}
	defer rows.Close()
	var evs []*store.Event
	var names []map[string]string
	for rows.Next() {
		var e store.Event
		var detail string
		vals := make([]string, len(extra))
		dst := []any{&e.ID, &e.TS, &e.APMAC, &e.ClientMAC, &e.Type, &e.VAP, &e.ESSID, &detail}
		for i := range vals {
			dst = append(dst, &vals[i])
		}
		if err := rows.Scan(dst...); err != nil {
			return nil, nil, 0, err
		}
		e.Detail = decodeDetail(detail)
		m := map[string]string{}
		for i, k := range extra {
			m[k] = vals[i]
		}
		evs = append(evs, &e)
		names = append(names, m)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, 0, err
	}
	// The page came first: when it is the whole result, it is the count, and
	// a sparse search over 90 days scans the table once instead of twice.
	total := q.Offset + len(evs)
	if len(evs) == q.Limit || (q.Offset > 0 && len(evs) == 0) {
		if err := db.QueryRowContext(ctx, `SELECT count(*)`+eventsCount+where, args...).Scan(&total); err != nil {
			return nil, nil, 0, err
		}
	}
	return evs, names, total, nil
}

func decodeDetail(s string) store.Doc {
	d := store.Doc{}
	_ = json.Unmarshal([]byte(s), &d)
	return d
}

func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	st := s.tableState(r, eventsDef)
	since := time.Now().Add(-rangeDur(st.Opts["range"])).UnixMilli()
	ps := eventsDef.PageSize
	evs, names, total, err := s.queryEvents(ctx, eventQuery{Since: since, State: st, Limit: ps, Offset: st.Page * ps})
	if err != nil {
		s.fail(w, r, 500, err)
		return
	}
	v := eventsDef.view(st)
	for i, e := range evs {
		n := names[i]
		cells := map[string]Cell{
			"time":       {Text: time.UnixMilli(e.TS).Local().Format("02 Jan 15:04:05"), Num: float64(e.TS) / 1000, Has: true},
			"type":       typeCell(e.Type),
			"client_mac": textCell(e.ClientMAC),
			"hostname":   textCell(n["hostname"]),
			"ap":         textCell(n["ap"]),
			"essid":      textCell(e.ESSID),
			"band":       textCell(n["band"]),
			"vap":        textCell(e.VAP),
			"detail":     textCell(eventDetail(e.Detail)),
		}
		if e.ClientMAC != "" {
			cells["client"] = linkCell("/clients/"+e.ClientMAC, firstNonEmpty(n["client"], e.ClientMAC))
		}
		if rs := e.Detail.Int("auth_rssi", 0); rs != 0 {
			cells["rssi"] = numCell(float64(rs), fmt.Sprint(rs))
		}
		v.Rows = append(v.Rows, Row{Cells: cells, Class: "ev-" + strings.ReplaceAll(e.Type, " ", "-")})
	}
	s.paging(v, len(evs), total)
	v.Summary = s.eventCounts(ctx, since, st)
	s.renderTable(w, r, "events", v, nil)
}

// paging fills the row range and previous/next pages for SQL tables.
func (s *Server) paging(v *TableView, n, total int) {
	ps := v.Def.PageSize
	v.Count, v.Total = n, total
	v.From, v.To = v.State.Page*ps+1, v.State.Page*ps+n
	if n == 0 {
		v.From = 0
	}
	if v.State.Page > 0 {
		v.Prev = v.State.Page - 1
	}
	if v.To < total {
		v.Next = v.State.Page + 1
	}
}

// eventCounts is the per-type summary above the table; each count links to
// the table filtered to that type.
func (s *Server) eventCounts(ctx context.Context, since int64, st TableState) template.HTML {
	rows, err := s.st.Reader().QueryContext(ctx, `SELECT type, count(*) FROM events WHERE ts >= ? GROUP BY type ORDER BY 2 DESC`, since)
	if err != nil {
		return ""
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var t string
		var n int
		if rows.Scan(&t, &n) != nil {
			continue
		}
		f := st
		f.ShowFilters = true
		f.Filters = map[string]string{"type": "=" + t}
		f.Page = 0
		cls := ""
		if strings.EqualFold(st.Filters["type"], "="+t) && st.ShowFilters {
			cls = ` aria-current="true"`
		}
		fmt.Fprintf(&b, `<a href="%s?%s"%s>%s <b>%d</b></a> `, eventsDef.Path,
			template.HTMLEscapeString(f.query(eventsDef, -1).Encode()), cls, template.HTMLEscapeString(t), n)
	}
	if b.Len() == 0 {
		return ""
	}
	return template.HTML(`<span class="chips">` + b.String() + `</span>`)
}

// ---- logs (remote syslog) ----

var logsDef = &TableDef{
	Page: "logs", Path: "/logs", DefaultSort: "time", DefaultDesc: true, PageSize: 300,
	Cols: []Col{
		{Key: "time", Label: "Time", Kind: KTime, TimeUnit: 1000, Default: true, Class: "nowrap", SQL: "ts"},
		{Key: "host", Label: "AP", Default: true, Class: "nowrap", SQL: "host"},
		{Key: "severity", Label: "Level", Default: true, Class: "nowrap",
			SQL: "CASE severity WHEN 0 THEN 'emerg' WHEN 1 THEN 'alert' WHEN 2 THEN 'crit' WHEN 3 THEN 'err' WHEN 4 THEN 'warning' WHEN 5 THEN 'notice' WHEN 6 THEN 'info' WHEN 7 THEN 'debug' ELSE '' END"},
		{Key: "sevnum", Label: "Level (0–7)", Kind: KNum, Class: "num", SQL: "severity"},
		{Key: "facility", Label: "Facility", Class: "nowrap",
			SQL: "CASE facility WHEN 0 THEN 'kern' WHEN 1 THEN 'user' WHEN 3 THEN 'daemon' WHEN 4 THEN 'auth' WHEN 5 THEN 'syslog' WHEN 10 THEN 'authpriv' ELSE CAST(facility AS TEXT) END"},
		{Key: "program", Label: "Program", Default: true, Class: "nowrap", SQL: "program"},
		{Key: "pid", Label: "PID", Kind: KNum, Class: "num", SQL: "pid"},
		{Key: "client_mac", Label: "Client", Title: "First client MAC in the message", Default: true, Class: "nowrap", SQL: "client_mac"},
		{Key: "msg", Label: "Message", Default: true, Class: "mono small wrap", SQL: "msg"},
	},
	Options: []Option{
		{Key: "range", Label: "Period", Default: "1h", Choices: [][2]string{{"1h", "1 hour"}, {"24h", "24 hours"}, {"7d", "7 days"}, {"14d", "14 days"}}},
		{Key: "level", Label: "Level", Default: "all", Choices: [][2]string{{"all", "all"}, {"6", "info and above"}, {"5", "notice and above"}, {"4", "warning and above"}, {"3", "errors"}}},
	},
}

func (s *Server) logs(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	st := s.tableState(r, logsDef)
	v := logsDef.view(st)
	if s.opts.Syslog == nil {
		v.Note = "Syslog receiver is off (-syslog-listen)."
		s.renderTable(w, r, "logs", v, nil)
		return
	}
	since := time.Now().Add(-rangeDur(st.Opts["range"])).UnixMilli()
	where, args := logsDef.sqlWhere(st, time.Now())
	args = append([]any{since}, args...)
	if lv := st.Opts["level"]; lv != "all" {
		where += " AND severity >= 0 AND severity <= " + map[string]string{"6": "6", "5": "5", "4": "4", "3": "3"}[lv]
	}
	db := s.opts.Syslog.R
	ps := logsDef.PageSize
	rows, err := db.QueryContext(ctx, `SELECT ts, host, severity, facility, program, pid, client_mac, msg FROM logs WHERE ts >= ?`+
		where+logsDef.sqlOrder(st)+", id DESC LIMIT ? OFFSET ?", append(args, ps, st.Page*ps)...)
	if err != nil {
		s.fail(w, r, 500, err)
		return
	}
	defer rows.Close()
	names := s.clientNames(ctx)
	n := 0
	for rows.Next() {
		var ts int64
		var host, prog, client, msg string
		var sev, fac, pid int
		if err := rows.Scan(&ts, &host, &sev, &fac, &prog, &pid, &client, &msg); err != nil {
			s.fail(w, r, 500, err)
			return
		}
		cells := map[string]Cell{
			"time":     {Text: time.UnixMilli(ts).Local().Format("02 Jan 15:04:05.000"), Num: float64(ts) / 1000, Has: true},
			"host":     textCell(host),
			"severity": textCell(syslogd.SeverityName(sev)),
			"sevnum":   numCell(float64(sev), fmt.Sprint(sev)),
			"facility": textCell(syslogd.FacilityName(fac)),
			"program":  textCell(prog),
			"msg":      textCell(msg),
		}
		if pid > 0 {
			cells["pid"] = numCell(float64(pid), fmt.Sprint(pid))
		}
		if client != "" {
			c := linkCell("/clients/"+client, client)
			if nm := names[client]; nm != "" {
				c.HTML = template.HTML(`<a href="/clients/` + url.PathEscape(client) + `" title="` + template.HTMLEscapeString(client) + `">` + template.HTMLEscapeString(nm) + `</a>`)
			}
			cells["client_mac"] = c
		}
		cls := ""
		if sev >= 0 && sev <= 3 {
			cls = "sev-err"
		} else if sev == 4 {
			cls = "sev-warn"
		}
		v.Rows = append(v.Rows, Row{Cells: cells, Class: cls})
		n++
	}
	total := st.Page*ps + n
	if n == ps || (st.Page > 0 && n == 0) {
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM logs WHERE ts >= ?`+where, args...).Scan(&total); err != nil {
			s.fail(w, r, 500, err)
			return
		}
	}
	s.paging(v, n, total)
	if s.opts.SyslogStats != nil {
		ss := s.opts.SyslogStats()
		v.Summary = template.HTML(fmt.Sprintf(`Receiver: %d datagrams since start, %d stored, %d undecodable, %d from unknown devices; last %s. Kept %s.`,
			ss.Received, ss.Stored, ss.Undecodable, ss.Unknown, template.HTMLEscapeString(agoTime(ss.LastAt)), days(s.opts.SyslogRetention)))
	}
	s.renderTable(w, r, "logs", v, nil)
}

func agoTime(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return ago(t.Unix())
}

// clientNames maps MAC to display name (alias, router comment, hostname).
func (s *Server) clientNames(ctx context.Context) map[string]string {
	out := map[string]string{}
	rows, err := s.st.Reader().QueryContext(ctx, `SELECT c.mac, COALESCE(NULLIF(c.name,''), NULLIF(rl.comment,''), NULLIF(c.hostname,''), NULLIF(rl.host_name,''), '')
		FROM clients c LEFT JOIN router_leases rl ON rl.mac = c.mac`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var m, n string
		if rows.Scan(&m, &n) == nil && n != "" {
			out[m] = n
		}
	}
	return out
}
