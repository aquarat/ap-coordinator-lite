package controller

import (
	"context"
	"encoding/json"
	"time"

	"github.com/aquarat/ap-coordinator-lite/internal/store"
)

// Routine RF quick scans (owner, 2026-11-05: an on/off switch and every
// 3/6/12/24 hours; off by default until the latency test is in).
//
// Runs are aligned to 03:00 local time, like the old controller's nightly
// scan: every 24 h = 03:00; 12 h = 03:00 and 15:00; 6 h = 03, 09, 15, 21;
// 3 h = every third hour from 00:00. Each run queues all bands (5 → 2.4 →
// 6 GHz) on every managed AP that isn't already scanning.

const scanScheduleKey = "_rf_scan_schedule"

var ScanIntervals = []int{3, 6, 12, 24}

type ScanSchedule struct {
	Enabled    bool  `json:"enabled"`
	EveryHours int   `json:"every_hours"`
	LastRun    int64 `json:"last_run"` // unix seconds
}

func (c *Controller) ScanScheduleGet(ctx context.Context) ScanSchedule {
	d, _ := c.st.Setting(ctx, scanScheduleKey)
	sc := ScanSchedule{EveryHours: 24}
	if d != nil {
		sc.Enabled = d.Bool("enabled", false)
		sc.EveryHours = d.Int("every_hours", 24)
		sc.LastRun = int64(d.Int("last_run", 0))
	}
	if !validInterval(sc.EveryHours) {
		sc.EveryHours = 24
	}
	return sc
}

func validInterval(h int) bool {
	for _, x := range ScanIntervals {
		if x == h {
			return true
		}
	}
	return false
}

func (c *Controller) ScanScheduleSet(ctx context.Context, enabled bool, every int) error {
	sc := c.ScanScheduleGet(ctx)
	if enabled && !sc.Enabled {
		sc.LastRun = time.Now().Unix() // first run at the next slot, not at once
	}
	sc.Enabled = enabled
	if validInterval(every) {
		sc.EveryHours = every
	}
	return c.putSchedule(ctx, sc)
}

func (c *Controller) putSchedule(ctx context.Context, sc ScanSchedule) error {
	return c.st.PutSetting(ctx, scanScheduleKey, store.Doc{"enabled": sc.Enabled, "every_hours": sc.EveryHours, "last_run": sc.LastRun})
}

// NextScanSlot is the first scheduled run strictly after t: the next whole
// local hour h with h mod every == 3 mod every.
func NextScanSlot(t time.Time, everyHours int) time.Time {
	h := time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), 0, 0, 0, t.Location())
	for {
		h = h.Add(time.Hour)
		if h.Hour()%everyHours == 3%everyHours {
			return h
		}
	}
}

// RunScanSchedule checks once a minute whether a scheduled run is due.
func (c *Controller) RunScanSchedule(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			c.scheduleTick(ctx, now)
		}
	}
}

func (c *Controller) scheduleTick(ctx context.Context, now time.Time) {
	sc := c.ScanScheduleGet(ctx)
	if !sc.Enabled {
		return
	}
	if now.Before(NextScanSlot(time.Unix(sc.LastRun, 0).In(now.Location()), sc.EveryHours)) {
		return
	}
	sc.LastRun = now.Unix()
	c.putSchedule(ctx, sc)
	devs, err := c.st.Devices(ctx)
	if err != nil {
		return
	}
	for _, d := range devs {
		if d.Mode != store.ModeManaged {
			continue
		}
		if err := c.RequestQuickScan(ctx, d.MAC, []string{"na", "ng", "6e"}, c.currentWidths(d), "schedule"); err != nil {
			c.log.Info("scheduled scan skipped", "mac", d.MAC, "reason", err)
		}
	}
}

// currentWidths reads each band's operating width from the last inform.
func (c *Controller) currentWidths(d *store.Device) map[string]int {
	out := map[string]int{}
	var inf Inform
	if d.LastInform == "" || json.Unmarshal([]byte(d.LastInform), &inf) != nil {
		return out
	}
	for _, v := range inf.VapTable {
		if v.Radio != "scan" && v.BW > 0 {
			out[v.Radio] = v.BW
		}
	}
	return out
}
