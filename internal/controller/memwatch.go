package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/aquarat/ap-coordinator-lite/internal/store"
)

// AP memory watchdog (owner, 2026-11-05; docs/memory.md).
//
// The Upstairs AP leaked unreclaimable kernel memory (SUnreclaim 226 ->
// 437 MB in 26 days, MemAvailable down to 58 MB) until it was rebooted. This
// watches each AP's memory use (system-stats.mem, % of RAM, sampled once a
// minute into ap_samples) and:
//
//   - warn: logs a "memory high" event when an AP has stayed at or above
//     WarnPct for a full hour, and "memory normal" when it drops back;
//   - reboot (opt-in): also reboots an AP that has stayed at or above
//     RebootPct for an hour, but only between 03:30 and 05:00 local time,
//     only while every other AP is online and has been up for an hour, at
//     most once per AP every 3 days and never two APs within 20 hours. The
//     reboot goes to managed APs only, as the controller's own "reboot"
//     reply on the AP's next stats inform.
//
// It also logs an "ap restarted" event whenever an AP's uptime goes
// backwards (power cuts, crashes, manual or watchdog reboots).

const (
	memWatchKey      = "_mem_watchdog"       // settings (owner's choices)
	memWatchStateKey = "_mem_watchdog_state" // per-AP state (the tick's own)

	MemWatchOff    = "off"
	MemWatchWarn   = "warn"
	MemWatchReboot = "reboot"

	memSustain       = time.Hour
	memMinSamples    = 45 // of the ~60 in memSustain: gaps don't count as "high"
	memHysteresis    = 2  // percentage points below WarnPct to count as normal again
	memRebootGapAP   = 72 * time.Hour
	memRebootGapAny  = 20 * time.Hour
	memOtherMinUp    = time.Hour
	memRebootExpiry  = 10 * time.Minute // a queued reboot not delivered by then is dropped
	memTrendSkip     = time.Hour        // ignore the first hour after boot (warm-up)
	memTrendMinSpan  = 6 * time.Hour
	memWindowStartHM = 3*60 + 30 // 03:30 local
	memWindowEndHM   = 5 * 60    // 05:00 local
)

// MemWatchModes are the choices offered in the UI, in order.
var MemWatchModes = [][2]string{
	{MemWatchOff, "Off"},
	{MemWatchWarn, "Warn only"},
	{MemWatchReboot, "Warn and reboot"},
}

// MemWatch is the owner's watchdog configuration.
type MemWatch struct {
	Mode      string  `json:"mode"`
	WarnPct   float64 `json:"warn_pct"`
	RebootPct float64 `json:"reboot_pct"`
}

// MemWatchAP is the watchdog's state for one AP.
type MemWatchAP struct {
	HighSince  int64 `json:"high_since,omitempty"`  // unix s: start of the current "memory high" episode
	LastReboot int64 `json:"last_reboot,omitempty"` // unix s: last reboot the watchdog sent
	BootTS     int64 `json:"boot_ts,omitempty"`     // unix s: now - uptime at the last check
}

func defaultMemWatch() MemWatch { return MemWatch{Mode: MemWatchWarn, WarnPct: 85, RebootPct: 90} }

func (c *Controller) MemWatchGet(ctx context.Context) MemWatch {
	m := defaultMemWatch()
	d, _ := c.st.Setting(ctx, memWatchKey)
	if d == nil {
		return m
	}
	switch v := d.String("mode"); v {
	case MemWatchOff, MemWatchWarn, MemWatchReboot:
		m.Mode = v
	}
	if v, ok := d["warn_pct"].(float64); ok {
		m.WarnPct = v
	}
	if v, ok := d["reboot_pct"].(float64); ok {
		m.RebootPct = v
	}
	return m
}

// MemWatchSet validates and saves the configuration.
func (c *Controller) MemWatchSet(ctx context.Context, m MemWatch) error {
	switch m.Mode {
	case MemWatchOff, MemWatchWarn, MemWatchReboot:
	default:
		return fmt.Errorf("unknown mode %q", m.Mode)
	}
	if m.WarnPct < 50 || m.WarnPct > 98 {
		return fmt.Errorf("warning level must be 50–98%%")
	}
	if m.RebootPct < m.WarnPct || m.RebootPct > 99 {
		return fmt.Errorf("reboot level must be between the warning level and 99%%")
	}
	return c.st.PutSetting(ctx, memWatchKey, store.Doc{"mode": m.Mode, "warn_pct": m.WarnPct, "reboot_pct": m.RebootPct})
}

func (c *Controller) memState(ctx context.Context) map[string]*MemWatchAP {
	out := map[string]*MemWatchAP{}
	d, _ := c.st.Setting(ctx, memWatchStateKey)
	if b, err := json.Marshal(d); err == nil {
		json.Unmarshal(b, &out)
	}
	for k, v := range out {
		if v == nil {
			delete(out, k)
		}
	}
	return out
}

func (c *Controller) putMemState(ctx context.Context, m map[string]*MemWatchAP) {
	var d store.Doc
	b, _ := json.Marshal(m)
	json.Unmarshal(b, &d)
	c.st.PutSetting(ctx, memWatchStateKey, d)
}

// MemTrend is an AP's memory growth since boot (excluding the warm-up hour).
type MemTrend struct {
	PctPerDay    float64 `json:"pct_per_day"`
	MBPerDay     float64 `json:"mb_per_day,omitempty"`
	Hours        float64 `json:"hours"`                    // span of samples used
	DaysToReboot float64 `json:"days_to_reboot,omitempty"` // at this rate, until RebootPct (0: not growing / n/a)
}

// MemAPStatus is the watchdog's view of one AP, for the UI and API.
type MemAPStatus struct {
	MAC        string    `json:"mac"`
	Name       string    `json:"name"`
	Online     bool      `json:"online"`
	Mem        float64   `json:"mem_pct"`
	TotalMB    int       `json:"mem_total_mb,omitempty"`
	Uptime     int64     `json:"uptime"`
	Trend      *MemTrend `json:"trend,omitempty"`
	HighSince  int64     `json:"high_since,omitempty"`
	LastReboot int64     `json:"last_reboot,omitempty"`
	// RebootBlocked says why the watchdog would not reboot this AP right
	// now even if it were over the reboot level ("" means it would).
	RebootBlocked string `json:"reboot_blocked,omitempty"`
}

// MemStatus reports every AP's memory and the watchdog's state.
func (c *Controller) MemStatus(ctx context.Context, now time.Time) ([]MemAPStatus, error) {
	cfg := c.MemWatchGet(ctx)
	state := c.memState(ctx)
	devs, err := c.st.Devices(ctx)
	if err != nil {
		return nil, err
	}
	var out []MemAPStatus
	for _, d := range devs {
		s := MemAPStatus{MAC: d.MAC, Name: d.Name, Online: online(d, now)}
		if st := state[d.MAC]; st != nil {
			s.HighSince, s.LastReboot = st.HighSince, st.LastReboot
		}
		samples, _ := c.st.APSamples(ctx, d.MAC, now.Add(-24*time.Hour).Unix())
		if n := len(samples); n > 0 {
			s.Mem, s.Uptime = samples[n-1].Mem, samples[n-1].Uptime
		}
		total := memTotal(d)
		s.TotalMB = int(total >> 20)
		s.Trend = memTrend(samples, total, cfg.RebootPct)
		s.RebootBlocked = c.rebootBlocked(cfg, state, d, devs, now)
		out = append(out, s)
	}
	return out, nil
}

func online(d *store.Device, now time.Time) bool {
	return now.Sub(time.Unix(d.LastSeen, 0)) < 90*time.Second
}

// memTotal is the AP's RAM in bytes, from the last inform's sys_stats.
func memTotal(d *store.Device) int64 {
	var inf struct {
		SysStats *SysStats `json:"sys_stats"`
	}
	if d.LastInform == "" || json.Unmarshal([]byte(d.LastInform), &inf) != nil || inf.SysStats == nil {
		return 0
	}
	return inf.SysStats.MemTotal
}

// memTrend fits a line to memory % against time over the samples since the
// last boot (skipping the warm-up hour). nil if under memTrendMinSpan.
func memTrend(samples []*store.APSample, totalBytes int64, rebootPct float64) *MemTrend {
	n := len(samples)
	if n < 2 {
		return nil
	}
	last := samples[n-1]
	from := last.TS - last.Uptime + int64(memTrendSkip.Seconds())
	var xs, ys []float64
	for _, a := range samples {
		if a.TS >= from && a.Mem > 0 {
			xs = append(xs, float64(a.TS-last.TS)/86400) // days, ≤ 0
			ys = append(ys, a.Mem)
		}
	}
	if len(xs) < 2 || (xs[len(xs)-1]-xs[0])*24 < memTrendMinSpan.Hours() {
		return nil
	}
	var mx, my float64
	for i := range xs {
		mx += xs[i]
		my += ys[i]
	}
	mx /= float64(len(xs))
	my /= float64(len(xs))
	var sxy, sxx float64
	for i := range xs {
		sxy += (xs[i] - mx) * (ys[i] - my)
		sxx += (xs[i] - mx) * (xs[i] - mx)
	}
	if sxx == 0 {
		return nil
	}
	t := &MemTrend{PctPerDay: sxy / sxx, Hours: (xs[len(xs)-1] - xs[0]) * 24}
	if totalBytes > 0 {
		t.MBPerDay = t.PctPerDay / 100 * float64(totalBytes) / (1 << 20)
	}
	if t.PctPerDay > 0.05 && last.Mem < rebootPct {
		t.DaysToReboot = (rebootPct - last.Mem) / t.PctPerDay
	}
	return t
}

// inRebootWindow reports whether t (local) is between 03:30 and 05:00.
func inRebootWindow(t time.Time) bool {
	hm := t.Hour()*60 + t.Minute()
	return hm >= memWindowStartHM && hm < memWindowEndHM
}

// rebootBlocked says why the watchdog may not reboot d now ("" if it may),
// leaving out the memory level itself.
func (c *Controller) rebootBlocked(cfg MemWatch, state map[string]*MemWatchAP, d *store.Device, devs []*store.Device, now time.Time) string {
	if cfg.Mode != MemWatchReboot {
		return "reboots are off (mode: " + cfg.Mode + ")"
	}
	if d.Mode != store.ModeManaged || !c.opts.AllowManaged {
		return "not a managed AP"
	}
	if st := state[d.MAC]; st != nil && st.LastReboot > 0 && now.Sub(time.Unix(st.LastReboot, 0)) < memRebootGapAP {
		return "the watchdog rebooted it less than 3 days ago"
	}
	others := 0
	for _, o := range devs {
		if o.MAC == d.MAC {
			continue
		}
		others++
		if st := state[o.MAC]; st != nil && st.LastReboot > 0 && now.Sub(time.Unix(st.LastReboot, 0)) < memRebootGapAny {
			return o.Name + " was rebooted by the watchdog in the last 20 hours"
		}
		if !online(o, now) {
			return o.Name + " is offline"
		}
		if up := c.lastUptime(o); up < int64(memOtherMinUp.Seconds()) {
			return o.Name + " has been up for less than an hour"
		}
	}
	if others == 0 {
		return "no other AP to carry the clients"
	}
	if !inRebootWindow(now.In(time.Local)) {
		return "outside 03:30–05:00"
	}
	return ""
}

func (c *Controller) lastUptime(d *store.Device) int64 {
	var inf struct {
		Uptime json.Number `json:"uptime"`
	}
	if d.LastInform == "" || json.Unmarshal([]byte(d.LastInform), &inf) != nil {
		return 0
	}
	up, _ := strconv.ParseInt(inf.Uptime.String(), 10, 64)
	return up
}

// RunMemWatch checks every AP once a minute.
func (c *Controller) RunMemWatch(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			c.memTick(ctx, now)
		}
	}
}

func (c *Controller) memTick(ctx context.Context, now time.Time) {
	cfg := c.MemWatchGet(ctx)
	state := c.memState(ctx)
	devs, err := c.st.Devices(ctx)
	if err != nil {
		return
	}
	changed := false
	for _, d := range devs {
		st := state[d.MAC]
		if st == nil {
			st = &MemWatchAP{}
			state[d.MAC] = st
			changed = true
		}
		samples, err := c.st.APSamples(ctx, d.MAC, now.Add(-memSustain).Unix())
		if err != nil || len(samples) == 0 {
			continue
		}
		last := samples[len(samples)-1]

		// Restarts: boot time moved forward.
		if last.Uptime > 0 {
			boot := last.TS - last.Uptime
			if st.BootTS != 0 && boot > st.BootTS+300 {
				byWatchdog := st.LastReboot > 0 && boot >= st.LastReboot-60 && now.Sub(time.Unix(st.LastReboot, 0)) < time.Hour
				c.st.AddEvent(ctx, &store.Event{TS: now.UnixMilli(), APMAC: d.MAC, Type: "ap restarted",
					Detail: store.Doc{"previous_uptime_s": boot - st.BootTS, "watchdog": byWatchdog, "mem_pct": last.Mem}})
				c.log.Info("ap restarted", "mac", d.MAC, "watchdog", byWatchdog)
			}
			if boot > st.BootTS+300 || st.BootTS == 0 {
				st.BootTS = boot
				changed = true
			}
		}
		if cfg.Mode == MemWatchOff {
			if st.HighSince != 0 {
				st.HighSince = 0
				changed = true
			}
			continue
		}

		lowest := math.Inf(1)
		for _, a := range samples {
			lowest = math.Min(lowest, a.Mem)
		}
		sustained := func(level float64) bool { return len(samples) >= memMinSamples && lowest >= level }

		switch {
		case st.HighSince == 0 && sustained(cfg.WarnPct):
			st.HighSince = now.Unix()
			changed = true
			det := store.Doc{"mem_pct": last.Mem, "warn_pct": cfg.WarnPct, "mode": cfg.Mode}
			if all, _ := c.st.APSamples(ctx, d.MAC, now.Add(-24*time.Hour).Unix()); len(all) > 0 {
				if t := memTrend(all, memTotal(d), cfg.RebootPct); t != nil {
					det["pct_per_day"] = math.Round(t.PctPerDay*100) / 100
				}
			}
			c.st.AddEvent(ctx, &store.Event{TS: now.UnixMilli(), APMAC: d.MAC, Type: "memory high", Detail: det})
			c.log.Warn("ap memory high", "mac", d.MAC, "mem", last.Mem, "for", memSustain)
		case st.HighSince != 0 && last.Mem < cfg.WarnPct-memHysteresis:
			c.st.AddEvent(ctx, &store.Event{TS: now.UnixMilli(), APMAC: d.MAC, Type: "memory normal",
				Detail: store.Doc{"mem_pct": last.Mem, "high_for_s": now.Unix() - st.HighSince}})
			st.HighSince = 0
			changed = true
		}

		if cfg.Mode == MemWatchReboot && sustained(cfg.RebootPct) {
			if why := c.rebootBlocked(cfg, state, d, devs, now); why != "" {
				c.log.Debug("memory watchdog: not rebooting", "mac", d.MAC, "mem", last.Mem, "reason", why)
				continue
			}
			reason := fmt.Sprintf("memory %.1f%% (≥ %.0f%% for an hour)", last.Mem, cfg.RebootPct)
			c.queueReboot(d.MAC, reason, now)
			st.LastReboot = now.Unix()
			changed = true
			c.st.AddEvent(ctx, &store.Event{TS: now.UnixMilli(), APMAC: d.MAC, Type: "ap reboot",
				Detail: store.Doc{"requested_by": "memory watchdog", "mem_pct": last.Mem, "reboot_pct": cfg.RebootPct}})
			c.st.Audit(ctx, "memory watchdog", "ap reboot", d.MAC+" "+reason)
			c.log.Warn("memory watchdog: rebooting AP", "mac", d.MAC, "reason", reason)
		}
	}
	if changed {
		c.putMemState(ctx, state)
	}
}

type queuedReboot struct {
	reason string
	at     time.Time
}

func (c *Controller) queueReboot(mac, reason string, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.reboots == nil {
		c.reboots = map[string]queuedReboot{}
	}
	c.reboots[mac] = queuedReboot{reason, now}
}

// takeReboot returns the reboot message for a queued reboot, once.
func (c *Controller) takeReboot(mac string, now time.Time) map[string]any {
	c.mu.Lock()
	q, ok := c.reboots[mac]
	delete(c.reboots, mac)
	c.mu.Unlock()
	if !ok {
		return nil
	}
	if now.Sub(q.at) > memRebootExpiry {
		c.log.Warn("queued reboot expired undelivered", "mac", mac, "queued", q.at)
		return nil
	}
	c.log.Warn("sending reboot", "mac", mac, "reason", q.reason)
	// docs/protocol.md §3.4. mcad handles it ("[reboot] reboot").
	return map[string]any{"_type": "reboot", "reboot_type": "soft", "server_time_in_utc": serverTime()}
}

// MemHigh maps each AP in a "memory high" episode to when it started.
func (c *Controller) MemHigh(ctx context.Context) map[string]int64 {
	out := map[string]int64{}
	if c.MemWatchGet(ctx).Mode == MemWatchOff {
		return out
	}
	for mac, st := range c.memState(ctx) {
		if st.HighSince != 0 {
			out[mac] = st.HighSince
		}
	}
	return out
}
