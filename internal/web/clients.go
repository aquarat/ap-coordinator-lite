package web

import (
	"context"
	"fmt"
	"html/template"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/aquarat/ap-coordinator-lite/internal/store"
)

var clientsDef = &TableDef{
	Page: "clients", Path: "/clients", DefaultSort: "name", AutoRefresh: 30,
	Cols: []Col{
		{Key: "status", Label: "Status", Default: true, Class: "nowrap"},
		{Key: "name", Label: "Name", Title: "Alias set here, else the router's DHCP comment, else the hostname", Default: true},
		{Key: "hostname", Label: "Hostname", Title: "As the AP reports it", Default: true},
		{Key: "mac", Label: "MAC", Default: true, Class: "mono nowrap"},
		{Key: "ip", Label: "IP", Kind: KNum, Default: true, Class: "mono nowrap"},
		{Key: "router_comment", Label: "Router comment", Title: "DHCP lease comment on the MikroTik"},
		{Key: "router_host", Label: "Router hostname", Title: "DHCP lease host-name on the MikroTik"},
		{Key: "ap", Label: "AP", Default: true, Class: "nowrap"},
		{Key: "essid", Label: "SSID", Default: true, Class: "nowrap"},
		{Key: "band", Label: "Band", Default: true, Class: "nowrap"},
		{Key: "channel", Label: "Channel", Kind: KNum, Class: "num"},
		{Key: "signal", Label: "Signal", Title: "dBm", Kind: KNum, Default: true, Class: "num nowrap"},
		{Key: "tx_rate", Label: "TX rate", Title: "AP → client PHY rate, Mbit/s (download)", Kind: KNum, Default: true, Class: "num"},
		{Key: "rx_rate", Label: "RX rate", Title: "Client → AP PHY rate, Mbit/s (upload)", Kind: KNum, Default: true, Class: "num"},
		{Key: "phy", Label: "Wi-Fi", Title: "Standard, spatial streams, channel width, MLO, 802.11r"},
		{Key: "uptime", Label: "Connected", Title: "Time since association", Kind: KNum, Default: true, Class: "nowrap num"},
		{Key: "data_tx", Label: "Data ↓", Title: "Bytes sent to the client this association", Kind: KNum, Class: "num nowrap"},
		{Key: "data_rx", Label: "Data ↑", Title: "Bytes received from the client this association", Kind: KNum, Class: "num nowrap"},
		{Key: "score", Label: "Score", Title: "Experience score, docs/experience-score.md", Kind: KNum, Default: true, Class: "num"},
		{Key: "issue", Label: "Main issue", Default: true, Class: "small muted"},
		{Key: "ap_sat", Label: "AP satisfaction", Title: "The AP's own undocumented figure", Kind: KNum, Class: "num"},
		{Key: "vlan", Label: "VLAN", Kind: KNum, Class: "num"},
		{Key: "locked", Label: "Locked to", Class: "nowrap"},
		{Key: "note", Label: "Note", Class: "small"},
		{Key: "last_seen", Label: "Last seen", Kind: KTime, Default: true, Class: "nowrap"},
		{Key: "first_seen", Label: "First seen", Kind: KTime, Class: "nowrap"},
	},
	Options: []Option{
		{Key: "offline", Label: "Offline", Default: "hide", Choices: [][2]string{
			{"hide", "hidden"}, {"1d", "seen in 24 h"}, {"7d", "seen in 7 days"}, {"30d", "seen in 30 days"}, {"all", "all"}}},
		{Key: "blocked", Label: "Blocked", Default: "show", Choices: [][2]string{
			{"show", "always shown"}, {"hide", "hidden"}, {"only", "only blocked"}}},
	},
}

func ipNum(s string) (float64, bool) {
	a, err := netip.ParseAddr(s)
	if err != nil || !a.Is4() {
		return 0, false
	}
	b := a.As4()
	return float64(uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])), true
}

func phyText(sv *StationView) string {
	var p []string
	switch {
	case sv.Is11be:
		p = append(p, "Wi-Fi 7")
	case sv.Is11ax:
		p = append(p, "Wi-Fi 6")
	}
	if sv.NSS > 0 {
		p = append(p, fmt.Sprintf("%dx%d", sv.NSS, sv.NSS))
	}
	if sv.ChWidth > 0 {
		p = append(p, fmt.Sprintf("%d MHz", sv.ChWidth))
	}
	if sv.IsMLO {
		p = append(p, "MLO")
	}
	if sv.Is11r {
		p = append(p, "11r")
	}
	return strings.Join(p, " · ")
}

// ClientRow is one client for the table and the API.
type ClientRow struct {
	MAC            string `json:"mac"`
	Status         string `json:"status"` // online, offline, blocked
	Name           string `json:"name"`   // display name
	Alias          string `json:"alias,omitempty"`
	Hostname       string `json:"hostname,omitempty"`
	IP             string `json:"ip,omitempty"`
	RouterComment  string `json:"router_comment,omitempty"`
	RouterHost     string `json:"router_hostname,omitempty"`
	APMAC          string `json:"ap_mac,omitempty"`
	AP             string `json:"ap,omitempty"`
	ESSID          string `json:"essid,omitempty"`
	Band           string `json:"band,omitempty"`
	Channel        int    `json:"channel,omitempty"`
	Signal         int    `json:"signal,omitempty"`
	TxRateKbps     int    `json:"tx_rate_kbps,omitempty"`
	RxRateKbps     int    `json:"rx_rate_kbps,omitempty"`
	Phy            string `json:"phy,omitempty"`
	UptimeSec      int64  `json:"uptime_s,omitempty"`
	TxBytes        int64  `json:"tx_bytes,omitempty"`
	RxBytes        int64  `json:"rx_bytes,omitempty"`
	Score          *int   `json:"score,omitempty"`
	MainIssue      string `json:"main_issue,omitempty"`
	APSatisfaction int    `json:"ap_satisfaction,omitempty"`
	VLAN           int    `json:"vlan,omitempty"`
	Blocked        bool   `json:"blocked"`
	LockedTo       string `json:"locked_to,omitempty"`
	Note           string `json:"note,omitempty"`
	LastSeen       int64  `json:"last_seen"`
	FirstSeen      int64  `json:"first_seen"`

	live *StationView
}

// clientRows merges the client table, live station data and the router's
// DHCP leases. Every known client is returned; callers filter.
func (s *Server) clientRows(ctx context.Context) ([]*ClientRow, error) {
	aps, err := s.aps(ctx)
	if err != nil {
		return nil, err
	}
	stas, err := s.stations(ctx, aps)
	if err != nil {
		return nil, err
	}
	all, err := s.st.Clients(ctx)
	if err != nil {
		return nil, err
	}
	leases, _ := s.st.RouterLeases(ctx)
	apNames := map[string]string{}
	for _, a := range aps {
		apNames[a.MAC] = a.Name
	}
	live := map[string]*StationView{}
	for _, sv := range stas {
		live[sv.MAC] = sv
	}
	known := map[string]*store.Client{}
	for _, c := range all {
		known[c.MAC] = c
	}
	for mac, sv := range live { // associated but not yet in the table
		if known[mac] == nil {
			c := &store.Client{MAC: mac, Hostname: sv.Hostname, LastSeen: time.Now().Unix()}
			known[mac] = c
			all = append(all, c)
		}
	}
	var out []*ClientRow
	for _, c := range all {
		r := &ClientRow{MAC: c.MAC, Alias: c.Name, Hostname: c.Hostname, IP: c.LastIP, Blocked: c.Blocked,
			Note: c.Note, LastSeen: c.LastSeen, FirstSeen: c.FirstSeen, APMAC: c.LastAPMAC, AP: apNames[c.LastAPMAC],
			ESSID: c.LastESSID, Band: bandName(c.LastRadio)}
		if c.FixedAPMAC != "" {
			r.LockedTo = apNames[c.FixedAPMAC]
			if r.LockedTo == "" {
				r.LockedTo = c.FixedAPMAC
			}
		}
		if l := leases[c.MAC]; l != nil {
			r.RouterComment, r.RouterHost = l.Comment, l.HostName
			if r.IP == "" {
				r.IP = l.Address
			}
		}
		r.Status = "offline"
		if sv := live[c.MAC]; sv != nil {
			r.live = sv
			r.Status = "online"
			if sv.Hostname != "" {
				r.Hostname = sv.Hostname
			}
			if sv.IP != "" {
				r.IP = sv.IP
			}
			r.APMAC, r.AP, r.ESSID, r.Band, r.Channel = sv.APMAC, sv.APName, sv.ESSID, bandName(sv.Band), sv.Channel
			r.Signal, r.TxRateKbps, r.RxRateKbps = sv.Signal, sv.TxRate, sv.RxRate
			r.Phy, r.UptimeSec, r.TxBytes, r.RxBytes = phyText(sv), sv.Uptime, sv.TxBytes, sv.RxBytes
			r.APSatisfaction, r.VLAN = sv.Satisfaction, sv.VLAN
			r.LastSeen = time.Now().Unix()
			if sv.HasScore {
				sc := sv.Score.Score
				r.Score = &sc
				if sv.Worst != nil {
					r.MainIssue = sv.Worst.Name + ": " + sv.Worst.Reason
				}
			}
		}
		if c.Blocked {
			r.Status = "blocked"
		}
		r.Name = firstNonEmpty(r.Alias, r.RouterComment, r.Hostname, r.RouterHost)
		out = append(out, r)
	}
	return out, nil
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

// visibleClient applies the page's offline/blocked options.
func visibleClient(r *ClientRow, opts map[string]string, now time.Time) bool {
	switch opts["blocked"] {
	case "only":
		return r.Blocked
	case "hide":
		if r.Blocked {
			return false
		}
	default:
		if r.Blocked {
			return true
		}
	}
	if r.live != nil {
		return true
	}
	age := now.Sub(time.Unix(r.LastSeen, 0))
	switch opts["offline"] {
	case "1d":
		return age <= 24*time.Hour
	case "7d":
		return age <= 7*24*time.Hour
	case "30d":
		return age <= 30*24*time.Hour
	case "all":
		return true
	}
	return false
}

func (r *ClientRow) tableRow() Row {
	esc := template.HTMLEscapeString
	cells := map[string]Cell{}
	status := Cell{Text: r.Status}
	switch r.Status {
	case "online":
		status.HTML = `<span class="dot on"></span> online`
	case "offline":
		status.HTML = `<span class="dot idle"></span> <span class="muted">offline</span>`
	case "blocked":
		status.HTML = `<span class="tag tag-bad">blocked</span>`
	}
	cells["status"] = status
	name := r.Name
	if name == "" {
		name = r.MAC
	}
	nc := linkCell("/clients/"+r.MAC, name)
	nc.Text = r.Name
	if r.Alias == "" && r.Name != "" {
		nc.HTML = template.HTML(`<a href="/clients/` + esc(r.MAC) + `" title="no alias set; from ` +
			map[bool]string{true: "the router comment", false: "the hostname"}[r.Name == r.RouterComment] + `">` + esc(name) + `</a>`)
	}
	cells["name"] = nc
	cells["hostname"] = textCell(r.Hostname)
	cells["mac"] = textCell(r.MAC)
	if n, ok := ipNum(r.IP); ok {
		cells["ip"] = numCell(n, r.IP)
	} else {
		cells["ip"] = textCell(r.IP)
	}
	cells["router_comment"] = textCell(r.RouterComment)
	cells["router_host"] = textCell(r.RouterHost)
	online := r.live != nil
	ap := Cell{Text: r.AP}
	if !online && r.AP != "" {
		ap.HTML = template.HTML(`<span class="muted" title="last AP">` + esc(r.AP) + `</span>`)
	}
	cells["ap"] = ap
	cells["essid"] = Cell{Text: r.ESSID, HTML: mutedIf(!online, r.ESSID)}
	cells["band"] = Cell{Text: r.Band, HTML: mutedIf(!online, r.Band)}
	if online {
		cells["channel"] = numCell(float64(r.Channel), fmt.Sprint(r.Channel))
		cells["signal"] = numCell(float64(r.Signal), fmt.Sprintf("%d dBm", r.Signal))
		cells["tx_rate"] = numCell(float64(r.TxRateKbps)/1000, fmt.Sprintf("%.0f", float64(r.TxRateKbps)/1000))
		cells["rx_rate"] = numCell(float64(r.RxRateKbps)/1000, fmt.Sprintf("%.0f", float64(r.RxRateKbps)/1000))
		cells["phy"] = textCell(r.Phy)
		cells["uptime"] = numCell(float64(r.UptimeSec), shortDur(r.UptimeSec))
		cells["data_tx"] = numCell(float64(r.TxBytes), humanBytes(r.TxBytes))
		cells["data_rx"] = numCell(float64(r.RxBytes), humanBytes(r.RxBytes))
		cells["ap_sat"] = numCell(float64(r.APSatisfaction), fmt.Sprint(r.APSatisfaction))
		if r.VLAN > 0 {
			cells["vlan"] = numCell(float64(r.VLAN), fmt.Sprint(r.VLAN))
		}
	}
	if r.Score != nil {
		c := numCell(float64(*r.Score), fmt.Sprint(*r.Score))
		c.HTML = template.HTML(fmt.Sprintf(`<span class="badge %s">%d</span>`, scoreClass(*r.Score), *r.Score))
		cells["score"] = c
	}
	cells["issue"] = textCell(r.MainIssue)
	cells["locked"] = textCell(r.LockedTo)
	cells["note"] = textCell(r.Note)
	cells["last_seen"] = timeCell(r.LastSeen, online)
	cells["first_seen"] = timeCell(r.FirstSeen, false)
	class := ""
	switch r.Status {
	case "blocked":
		class = "row-blocked"
	case "offline":
		class = "row-offline"
	}
	return Row{Cells: cells, Class: class}
}

func mutedIf(b bool, s string) template.HTML {
	if b && s != "" {
		return template.HTML(`<span class="muted">` + template.HTMLEscapeString(s) + `</span>`)
	}
	return ""
}

// shortDur: 3d 4h, 5h 12m, 7m.
func shortDur(sec int64) string {
	d := time.Duration(sec) * time.Second
	switch {
	case d >= 24*time.Hour:
		return fmt.Sprintf("%dd %dh", int(d.Hours())/24, int(d.Hours())%24)
	case d >= time.Hour:
		return fmt.Sprintf("%dh %dm", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%dm", int(d.Minutes()))
}

func (s *Server) clients(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	st := s.tableState(r, clientsDef)
	rows, err := s.clientRows(ctx)
	if err != nil {
		s.fail(w, r, 500, err)
		return
	}
	now := time.Now()
	var trs []Row
	online, blocked := 0, 0
	for _, cr := range rows {
		if cr.live != nil {
			online++
		}
		if cr.Blocked {
			blocked++
		}
		if visibleClient(cr, st.Opts, now) {
			trs = append(trs, cr.tableRow())
		}
	}
	v := clientsDef.view(st)
	v.Rows = clientsDef.applyRows(st, trs, now)
	v.Count, v.Total, v.From, v.To = len(v.Rows), len(v.Rows), 1, len(v.Rows)
	v.Summary = template.HTML(fmt.Sprintf(`<b>%d</b> connected · %d known · %d blocked`, online, len(rows), blocked))
	if t, ok := s.routerSyncedAt(ctx); ok {
		v.Note = "Router leases synced " + ago(t)
	}
	s.renderTable(w, r, "clients", v, nil)
}

func (s *Server) routerSyncedAt(ctx context.Context) (int64, bool) {
	var t int64
	err := s.st.Reader().QueryRowContext(ctx, `SELECT COALESCE(MAX(updated),0) FROM router_leases`).Scan(&t)
	return t, err == nil && t > 0
}
