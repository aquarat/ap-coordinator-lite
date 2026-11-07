package controller

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/aquarat/ap-coordinator-lite/internal/store"
)

// On-demand RF "quick scans" (docs/protocol.md §13, docs/rf.md). Only
// quick-scan is implemented: the full spectrum-scan replaces every WLAN and
// takes the AP offline for minutes.
//
// A quick scan runs on the band's client-serving radio (wifi0/1/2), through
// an existing client VAP, without a config change; the dedicated scan radio
// is not used. Clients stay associated but the radio briefly goes
// off-channel: its latency impact is what the owner is measuring
// (2026-11-05). One band at a time per AP, never on notif replies, and only
// for managed APs (it shares their safety catch).

// Band codes for scan-band.
var scanBandCode = map[string]int{"ng": 0, "na": 1, "6e": 2}

// Widths the AP accepts per band (MHz) and the old controller's nightly defaults.
var scanWidths = map[string][]int{"ng": {20, 40}, "na": {20, 40, 80, 160, 240}, "6e": {20, 40, 80, 160, 320}}
var scanDefaultWidth = map[string]int{"ng": 20, "na": 80, "6e": 160}

const scanTimeout = 2 * time.Minute

// ScanPoint is live per-channel progress from EVT_AP_QuickScanEvent.
type ScanPoint struct {
	Band         string `json:"band"`
	Channel      int    `json:"channel"`
	Width        int    `json:"width"`
	Utilization  int    `json:"utilization"`
	Interference int    `json:"interference"`
}

// ScanJob is one band's quick scan on one AP.
type ScanJob struct {
	Band        string      `json:"band"`
	Width       int         `json:"width"`
	RequestedBy string      `json:"requested_by"`
	Requested   time.Time   `json:"requested"`
	Delivered   time.Time   `json:"delivered"`
	SawScanning time.Time   `json:"saw_scanning"`
	Finished    time.Time   `json:"finished"`
	Result      string      `json:"result"` // "", "done", "timed out", "cancelled"
	Progress    []ScanPoint `json:"progress"`
}

// ScanStatus is the scan state of one AP: the current/last job and what is queued.
type ScanStatus struct {
	Current *ScanJob   `json:"current,omitempty"`
	Queue   []*ScanJob `json:"queue,omitempty"`
	Last    []*ScanJob `json:"last,omitempty"` // finished jobs, newest first (up to 6)
}

type scanState struct {
	mu  sync.Mutex
	aps map[string]*ScanStatus
}

func (c *Controller) scans() *scanState {
	c.scanOnce.Do(func() { c.scanSt = &scanState{aps: map[string]*ScanStatus{}} })
	return c.scanSt
}

// ValidScanWidth picks the width for a band: want if the AP accepts it,
// else the old controller's nightly default.
func ValidScanWidth(band string, want int) int {
	for _, w := range scanWidths[band] {
		if w == want {
			return w
		}
	}
	return scanDefaultWidth[band]
}

// RequestQuickScan queues quick scans of the given bands (with widths) on
// one AP. They run one at a time, delivered on the AP's next full inform.
func (c *Controller) RequestQuickScan(ctx context.Context, mac string, bands []string, widths map[string]int, user string) error {
	dev, err := c.st.Device(ctx, mac)
	if err != nil || dev == nil {
		return fmt.Errorf("no such device")
	}
	if dev.Mode != store.ModeManaged || !c.opts.AllowManaged {
		return fmt.Errorf("scans are sent only to managed APs")
	}
	s := c.scans()
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.aps[dev.MAC]
	if st == nil {
		st = &ScanStatus{}
		s.aps[dev.MAC] = st
	}
	if st.Current != nil && st.Current.Result == "" || len(st.Queue) > 0 {
		return fmt.Errorf("a scan is already running on %s", dev.Name)
	}
	now := time.Now()
	for _, b := range bands {
		if _, ok := scanBandCode[b]; !ok {
			return fmt.Errorf("unknown band %q", b)
		}
		st.Queue = append(st.Queue, &ScanJob{Band: b, Width: ValidScanWidth(b, widths[b]), RequestedBy: user, Requested: now})
	}
	c.log.Info("quick scan requested", "mac", dev.MAC, "bands", bands, "by", user)
	return nil
}

// ScanStatusOf returns a copy of an AP's scan state.
func (c *Controller) ScanStatusOf(mac string) ScanStatus {
	s := c.scans()
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.aps[mac]
	if st == nil {
		return ScanStatus{}
	}
	cp := func(j *ScanJob) *ScanJob {
		if j == nil {
			return nil
		}
		x := *j
		x.Progress = append([]ScanPoint(nil), j.Progress...)
		return &x
	}
	out := ScanStatus{Current: cp(st.Current)}
	for _, j := range st.Queue {
		out.Queue = append(out.Queue, cp(j))
	}
	for _, j := range st.Last {
		out.Last = append(out.Last, cp(j))
	}
	return out
}

// scanTick advances an AP's scan state on a full inform and returns the
// command to deliver now, if any.
func (c *Controller) scanTick(ctx context.Context, dev *store.Device, inf *Inform, now time.Time) map[string]any {
	s := c.scans()
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.aps[dev.MAC]
	if st == nil {
		return nil
	}
	if j := st.Current; j != nil && j.Result == "" && !j.Delivered.IsZero() {
		age := int64(-1)
		for _, r := range inf.RadioTable {
			if r.Radio == j.Band && len(r.SpectrumTable) > 0 {
				age = r.SpectrumTableTime
			}
		}
		since := int64(now.Sub(j.Delivered).Seconds())
		switch {
		case inf.QuickScanScanning:
			if j.SawScanning.IsZero() {
				j.SawScanning = now
			}
		case !j.SawScanning.IsZero() || (age >= 0 && age < since && since > 5):
			j.Result, j.Finished = "done", now
		case now.Sub(j.Delivered) > scanTimeout:
			j.Result, j.Finished = "timed out", now
		}
		if j.Result != "" {
			c.finishScan(ctx, dev, st, j)
		}
	}
	if (st.Current == nil || st.Current.Result != "") && len(st.Queue) > 0 && !inf.QuickScanScanning {
		j := st.Queue[0]
		st.Queue = st.Queue[1:]
		j.Delivered = now
		st.Current = j
		c.log.Info("quick scan sent", "mac", dev.MAC, "band", j.Band, "width", j.Width)
		return map[string]any{
			"_type": "cmd", "cmd": "quick-scan",
			"scan-band": scanBandCode[j.Band], "scan-bw": j.Width,
			"server_time_in_utc": serverTime(),
		}
	}
	return nil
}

// finishScan records a finished job (caller holds s.mu).
func (c *Controller) finishScan(ctx context.Context, dev *store.Device, st *ScanStatus, j *ScanJob) {
	st.Last = append([]*ScanJob{j}, st.Last...)
	if len(st.Last) > 6 {
		st.Last = st.Last[:6]
	}
	dur := j.Finished.Sub(j.Delivered).Round(time.Second)
	c.log.Info("quick scan finished", "mac", dev.MAC, "band", j.Band, "result", j.Result, "after", dur)
	c.st.AddEvent(ctx, &store.Event{TS: j.Finished.UnixMilli(), APMAC: dev.MAC, Type: "rf scan",
		Detail: store.Doc{"band": j.Band, "width": j.Width, "result": j.Result, "duration_s": int(dur.Seconds()),
			"requested_by": j.RequestedBy, "channels_reported": len(j.Progress)}})
	c.st.Audit(ctx, j.RequestedBy, "rf quick scan", fmt.Sprintf("%s %s/%d MHz: %s after %s", dev.MAC, j.Band, j.Width, j.Result, dur))
}

// scanEvent stores one EVT_AP_QuickScanEvent as live progress. It reports
// whether the notification was a scan event.
func (c *Controller) scanEvent(dev *store.Device, n Notif) bool {
	if n.S("event_string") != "EVT_AP_QuickScanEvent" {
		return false
	}
	p := ScanPoint{Band: n.S("radio"), Channel: notifInt(n, "channel"), Width: notifInt(n, "width"),
		Utilization: notifInt(n, "utilization"), Interference: notifInt(n, "interference")}
	s := c.scans()
	s.mu.Lock()
	defer s.mu.Unlock()
	if st := s.aps[dev.MAC]; st != nil && st.Current != nil && st.Current.Result == "" {
		st.Current.Progress = append(st.Current.Progress, p)
	}
	return true
}

func notifInt(n Notif, k string) int {
	switch v := n[k].(type) {
	case float64:
		return int(v)
	case string:
		i, _ := strconv.Atoi(v)
		return i
	}
	return 0
}
