package web

import (
	"fmt"
	"html/template"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/aquarat/ap-coordinator-lite/internal/store"
)

// RF page (2026-11-05, docs/rf.md): how busy each AP's operating channels
// are (from the per-minute radio samples), the per-channel spectrum survey
// from the last RF scan, and the networks the APs hear.

type rfRadio struct {
	Band    string
	Channel int
	Width   int
	U       *store.RadioUsage
}

type rfAP struct {
	*APView
	Radios []rfRadio
	Scans  []*rfScan
}

type rfScan struct {
	Band     string
	Width    int
	ScanTS   int64
	Points   []store.SpectrumPoint
	Current  int // operating channel now
	MaxUtil  int
	Stale    bool
	Previous []*store.SpectrumScan
}

var rfRanges = [][2]string{{"24h", "24 hours"}, {"7d", "7 days"}, {"30d", "30 days"}}

func (s *Server) rf(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	// Period: query parameter, else saved, else 7 days.
	var pref struct {
		Range string `json:"range"`
	}
	if v := r.URL.Query().Get("range"); v != "" {
		pref.Range = v
		s.st.PutPref(ctx, userOf(r), "rf", pref)
	} else {
		s.st.Pref(ctx, userOf(r), "rf", &pref)
	}
	ok := false
	for _, c := range rfRanges {
		ok = ok || c[0] == pref.Range
	}
	if !ok {
		pref.Range = "7d"
	}
	since := time.Now().Add(-rangeDur(pref.Range))
	aps, err := s.aps(ctx)
	if err != nil {
		s.fail(w, r, 500, err)
		return
	}
	usage, err := s.st.RadioUsageStats(ctx, since.Unix(), time.Local)
	if err != nil {
		s.fail(w, r, 500, err)
		return
	}
	scans, _ := s.st.SpectrumScans(ctx, time.Now().Add(-90*24*time.Hour).Unix())
	var out []*rfAP
	for _, ap := range aps {
		a := &rfAP{APView: ap}
		cur := map[string]int{}
		for _, rv := range ap.Radios {
			rr := rfRadio{Band: rv.Band, Channel: rv.Channel, Width: rv.BW}
			for _, u := range usage {
				if u.APMAC == ap.MAC && u.Radio == rv.Band {
					rr.U = u
				}
			}
			cur[rv.Band] = rv.Channel
			a.Radios = append(a.Radios, rr)
		}
		seen := map[string]*rfScan{}
		for _, sc := range scans { // newest first
			if sc.APMAC != ap.MAC {
				continue
			}
			if x := seen[sc.Radio]; x != nil {
				x.Previous = append(x.Previous, sc)
				continue
			}
			// One card per width: a scan at another width adds entries.
			byW := map[int][]store.SpectrumPoint{}
			var ws []int
			for _, p := range sc.Points {
				if byW[p.Width] == nil {
					ws = append(ws, p.Width)
				}
				byW[p.Width] = append(byW[p.Width], p)
			}
			sort.Ints(ws)
			for i, wd := range ws {
				x := &rfScan{Band: sc.Radio, Width: wd, ScanTS: sc.ScanTS, Points: byW[wd], Current: cur[sc.Radio],
					Stale: time.Since(time.Unix(sc.ScanTS, 0)) > 7*24*time.Hour}
				for _, p := range x.Points {
					x.MaxUtil = max(x.MaxUtil, p.Utilization)
				}
				if i == 0 {
					seen[sc.Radio] = x
				}
				a.Scans = append(a.Scans, x)
			}
		}
		order := map[string]int{"ng": 0, "na": 1, "6e": 2}
		sort.SliceStable(a.Scans, func(i, j int) bool { return order[a.Scans[i].Band] < order[a.Scans[j].Band] })
		out = append(out, a)
	}
	ns, _ := s.st.Neighbors(ctx, time.Now().Add(-time.Hour).Unix())
	strongest := map[string][]*store.Neighbor{}
	seenB := map[string]bool{}
	for _, n := range ns { // strongest first; one row per BSSID
		if n.Own || seenB[n.BSSID] || len(strongest[n.Band]) >= 6 {
			continue
		}
		seenB[n.BSSID] = true
		strongest[n.Band] = append(strongest[n.Band], n)
	}
	others := 0
	uniq := map[string]bool{}
	for _, n := range ns {
		if !n.Own && !uniq[n.BSSID] {
			uniq[n.BSSID] = true
			others++
		}
	}
	data := map[string]any{"APs": out, "Range": pref.Range, "Ranges": rfRanges, "Strongest": strongest,
		"Bands": []string{"ng", "na", "6e"}, "Neighbours": others}
	s.addScanState(r, data)
	s.render(w, r, "rf", data)
}

// ---- rendering helpers (template funcs) ----

// hourBars draws a 24-hour profile (local time) as an inline SVG.
func hourBars(h [24]float64) template.HTML {
	const w, ht = 240.0, 40.0
	var b strings.Builder
	fmt.Fprintf(&b, `<svg class="hours" viewBox="0 0 %.0f %.0f" preserveAspectRatio="none" role="img" aria-label="average busy %% by hour of day">`, w, ht+12)
	bw := w / 24
	for i, v := range h {
		if v < 0 {
			continue
		}
		bh := math.Max(1, v/100*ht)
		fmt.Fprintf(&b, `<rect x="%.1f" y="%.1f" width="%.1f" height="%.1f"><title>%02d:00 %.0f%%</title></rect>`, float64(i)*bw+1, ht-bh, bw-2, bh, i, v)
	}
	for _, i := range []int{0, 6, 12, 18} {
		fmt.Fprintf(&b, `<text x="%.1f" y="%.0f">%02d</text>`, float64(i)*bw+1, ht+11, i)
	}
	b.WriteString(`</svg>`)
	return template.HTML(b.String())
}

// splitBar is a 0-100% bar: this AP's own airtime, then everyone else's.
func splitBar(ours, other float64) template.HTML {
	o, x := math.Max(0, math.Min(100, ours)), math.Max(0, math.Min(100-ours, other))
	return template.HTML(fmt.Sprintf(`<svg class="split" viewBox="0 0 100 10" preserveAspectRatio="none" role="img" aria-label="ours %.0f%%, others %.0f%%">`+
		`<rect class="bg" width="100" height="10"/><rect class="ours" width="%.1f" height="10"/><rect class="other" x="%.1f" width="%.1f" height="10"/></svg>`,
		ours, other, o, o, x))
}

// spectrumBars draws one band's per-channel survey: bar height is
// utilisation, the operating channel is highlighted.
func spectrumBars(sc *rfScan) template.HTML {
	n := len(sc.Points)
	if n == 0 {
		return ""
	}
	bw := 34.0
	w, ht := float64(n)*bw, 80.0
	var b strings.Builder
	fmt.Fprintf(&b, `<svg class="spectrum" viewBox="0 0 %.0f %.0f" role="img" aria-label="utilisation per channel">`, w, ht+30)
	for i, p := range sc.Points {
		bh := math.Max(1, float64(p.Utilization)/100*ht)
		cls := ""
		if p.Channel == sc.Current {
			cls = ` class="cur"`
		}
		x := float64(i) * bw
		fmt.Fprintf(&b, `<rect%s x="%.1f" y="%.1f" width="%.1f" height="%.1f"><title>ch %d: %d%% busy, interference %d dBm</title></rect>`,
			cls, x+3, ht-bh, bw-6, bh, p.Channel, p.Utilization, p.Interference)
		fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" class="v">%d</text>`, x+bw/2, ht-bh-3, p.Utilization)
		fmt.Fprintf(&b, `<text x="%.1f" y="%.1f"%s>%d</text>`, x+bw/2, ht+13, cls, p.Channel)
		fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" class="i">%d</text>`, x+bw/2, ht+26, p.Interference)
	}
	b.WriteString(`</svg>`)
	return template.HTML(b.String())
}

// ---- neighbours table ----

var neighborsDef = &TableDef{
	Page: "neighbors", Path: "/rf/neighbors", DefaultSort: "signal", DefaultDesc: true,
	Cols: []Col{
		{Key: "essid", Label: "SSID", Default: true},
		{Key: "bssid", Label: "BSSID", Default: true, Class: "mono nowrap"},
		{Key: "band", Label: "Band", Default: true, Class: "nowrap"},
		{Key: "channel", Label: "Channel", Kind: KNum, Default: true, Class: "num"},
		{Key: "bw", Label: "Width", Title: "MHz", Kind: KNum, Default: true, Class: "num"},
		{Key: "signal", Label: "Signal", Title: "dBm, as heard by that AP", Kind: KNum, Default: true, Class: "num nowrap"},
		{Key: "ap", Label: "Heard by", Default: true, Class: "nowrap"},
		{Key: "source", Label: "Radio", Title: "scan: the dedicated scanning radio; radio: a client-serving radio", Default: true},
		{Key: "security", Label: "Security", Default: true, Class: "small"},
		{Key: "unifi", Label: "UniFi", Class: "nowrap"},
		{Key: "last_seen", Label: "Last heard", Kind: KTime, Default: true, Class: "nowrap"},
		{Key: "first_seen", Label: "First heard", Kind: KTime, Class: "nowrap"},
	},
	Options: []Option{
		{Key: "seen", Label: "Heard in", Default: "1h", Choices: [][2]string{{"1h", "1 hour"}, {"24h", "24 hours"}, {"7d", "7 days"}, {"30d", "30 days"}}},
		{Key: "own", Label: "Our APs", Default: "hide", Choices: [][2]string{{"hide", "hidden"}, {"show", "shown"}}},
	},
}

func (s *Server) neighbors(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	st := s.tableState(r, neighborsDef)
	ns, err := s.st.Neighbors(ctx, time.Now().Add(-rangeDur(st.Opts["seen"])).Unix())
	if err != nil {
		s.fail(w, r, 500, err)
		return
	}
	aps, _ := s.aps(ctx)
	names := map[string]string{}
	for _, a := range aps {
		names[a.MAC] = a.Name
	}
	var rows []Row
	for _, n := range ns {
		if n.Own && st.Opts["own"] != "show" {
			continue
		}
		essid := n.ESSID
		c := map[string]Cell{
			"essid":      textCell(essid),
			"bssid":      textCell(n.BSSID),
			"band":       textCell(bandName(n.Band)),
			"channel":    numCell(float64(n.Channel), fmt.Sprint(n.Channel)),
			"bw":         numCell(float64(n.BW), fmt.Sprint(n.BW)),
			"signal":     numCell(float64(n.Signal), fmt.Sprintf("%d dBm", n.Signal)),
			"ap":         textCell(names[n.APMAC]),
			"source":     textCell(n.Source),
			"security":   textCell(n.Security),
			"last_seen":  timeCell(n.LastSeen, false),
			"first_seen": timeCell(n.FirstSeen, false),
		}
		if essid == "" {
			c["essid"] = Cell{Text: "", HTML: `<span class="muted">(hidden)</span>`}
		}
		if n.IsUniFi {
			c["unifi"] = textCell(map[bool]string{true: "ours", false: "UniFi"}[n.Own])
		}
		rows = append(rows, Row{Cells: c})
	}
	v := neighborsDef.view(st)
	v.Rows = neighborsDef.applyRows(st, rows, time.Now())
	v.Count, v.Total, v.From, v.To = len(v.Rows), len(v.Rows), 1, len(v.Rows)
	v.Summary = template.HTML(`One row per network per AP that heard it. The dedicated scanning radio hears every band continuously; serving radios report what they hear on their own channel.`)
	s.renderTable(w, r, "neighbors", v, nil)
}
