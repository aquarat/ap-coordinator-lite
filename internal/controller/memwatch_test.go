package controller

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/aquarat/ap-coordinator-lite/internal/store"
)

const otherMAC = "94:2a:6f:00:00:02"

// memSamples writes one AP sample a minute for the hour before now.
func memSamples(t *testing.T, st *store.Store, mac string, now time.Time, mem float64, bootAgo time.Duration) {
	t.Helper()
	for i := 70; i >= 0; i-- {
		ts := now.Add(-time.Duration(i) * time.Minute)
		up := int64(bootAgo.Seconds()) - int64(i*60)
		if err := st.AddAPSample(context.Background(), &store.APSample{TS: ts.Unix(), APMAC: mac, Mem: mem, Uptime: up}); err != nil {
			t.Fatal(err)
		}
	}
}

func eventCount(t *testing.T, st *store.Store, typ string) int {
	t.Helper()
	evs, err := st.Events(context.Background(), "", 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range evs {
		if e.Type == typ {
			n++
		}
	}
	return n
}

func TestMemWatchWarnThenReboot(t *testing.T) {
	c, st := setup(t, store.ModeManaged, fakeCfg{ver: "A"}, Options{AllowManaged: true})
	ctx := context.Background()
	now := time.Date(2026, 11, 6, 4, 0, 0, 0, time.Local) // inside 03:30–05:00
	other := &store.Device{MAC: otherMAC, Name: "Downstairs", Adopted: true, Mode: store.ModeManaged,
		LastSeen: now.Add(-10 * time.Minute).Unix(), LastInform: `{"uptime": 7200}`} // offline
	st.PutDevice(ctx, other)
	memSamples(t, st, testMAC.String(), now, 92, 26*24*time.Hour)
	memSamples(t, st, otherMAC, now, 70, 65*24*time.Hour)

	// Default: warn only.
	if m := c.MemWatchGet(ctx); m.Mode != MemWatchWarn || m.WarnPct != 85 || m.RebootPct != 90 {
		t.Fatalf("defaults %+v", m)
	}
	c.memTick(ctx, now)
	c.memTick(ctx, now.Add(time.Minute))
	if n := eventCount(t, st, "memory high"); n != 1 {
		t.Fatalf("want one memory-high event per episode, got %d", n)
	}
	if c.reboots[testMAC.String()].reason != "" || eventCount(t, st, "ap reboot") != 0 {
		t.Fatal("warn mode must never reboot")
	}

	// Reboot mode, but the other AP is offline.
	if err := c.MemWatchSet(ctx, MemWatch{Mode: MemWatchReboot, WarnPct: 85, RebootPct: 90}); err != nil {
		t.Fatal(err)
	}
	c.memTick(ctx, now.Add(2*time.Minute))
	if eventCount(t, st, "ap reboot") != 0 {
		t.Fatal("must not reboot while the other AP is offline")
	}
	// Other AP online but outside the window.
	late := now.Add(70 * time.Minute) // 05:10
	other.LastSeen = late.Unix()
	st.PutDevice(ctx, other)
	devs, _ := st.Devices(ctx)
	d0, _ := st.Device(ctx, testMAC.String())
	if why := c.rebootBlocked(c.MemWatchGet(ctx), c.memState(ctx), d0, devs, late); why != "outside 03:30–05:00" {
		t.Fatalf("at 05:10 got %q", why)
	}
	// Other AP online, in the window: reboot queued once.
	other.LastSeen = now.Add(3 * time.Minute).Unix()
	st.PutDevice(ctx, other)
	c.memTick(ctx, now.Add(3*time.Minute))
	c.memTick(ctx, now.Add(4*time.Minute))
	if n := eventCount(t, st, "ap reboot"); n != 1 {
		t.Fatalf("want exactly one reboot, got %d", n)
	}
	// The other AP (also high, say) is not rebooted the same night.
	memSamples(t, st, otherMAC, now.Add(5*time.Minute), 95, 65*24*time.Hour)
	d, _ := st.Device(ctx, testMAC.String())
	d.LastSeen, d.LastInform = now.Add(5*time.Minute).Unix(), `{"uptime": 7200}`
	st.PutDevice(ctx, d)
	other.LastSeen = now.Add(5 * time.Minute).Unix()
	st.PutDevice(ctx, other)
	c.memTick(ctx, now.Add(5*time.Minute))
	if n := eventCount(t, st, "ap reboot"); n != 1 {
		t.Fatalf("second AP rebooted within 20 h: %d reboots", n)
	}

	// Delivered once, on a stats inform, and dropped if stale.
	if m := c.takeReboot(testMAC.String(), now.Add(4*time.Minute)); m["_type"] != "reboot" || m["reboot_type"] != "soft" {
		t.Fatalf("reboot message %v", m)
	}
	if m := c.takeReboot(testMAC.String(), now.Add(4*time.Minute)); m != nil {
		t.Fatal("reboot must be sent once")
	}
	c.queueReboot(testMAC.String(), "x", now)
	if m := c.takeReboot(testMAC.String(), now.Add(11*time.Minute)); m != nil {
		t.Fatal("a stale queued reboot must be dropped")
	}

	// The AP comes back: restart logged, memory normal again.
	later := now.Add(10 * time.Minute)
	memSamples(t, st, testMAC.String(), later, 45, 3*time.Minute)
	for i := 0; i < 3; i++ { // overwrite the last few minutes with post-boot samples
		st.AddAPSample(ctx, &store.APSample{TS: later.Add(-time.Duration(i) * time.Minute).Unix(), APMAC: testMAC.String(), Mem: 45, Uptime: int64(180 - i*60)})
	}
	c.memTick(ctx, later)
	if eventCount(t, st, "ap restarted") != 1 || eventCount(t, st, "memory normal") != 1 {
		t.Fatalf("restarted=%d normal=%d", eventCount(t, st, "ap restarted"), eventCount(t, st, "memory normal"))
	}
}

func TestMemWatchDeliveredOnStatsInformOnly(t *testing.T) {
	c, st := setup(t, store.ModeManaged, fakeCfg{ver: "A"}, Options{AllowManaged: true})
	ctx := context.Background()
	d, _ := st.Device(ctx, testMAC.String())
	p, _ := Desired(ctx, st, fakeCfg{ver: "A"}, d)
	stats := map[string]any{"mac": testMAC.String(), "cfgversion": p.CfgVersion, "vap_table": []any{}}
	post(t, c, informBody(t, stats, testKey)) // just-connected setparam
	c.queueReboot(testMAC.String(), "test", time.Now())
	if _, m := post(t, c, informBody(t, map[string]any{"mac": testMAC.String(), "inform_as_notif": true}, testKey)); m["_type"] != "noop" {
		t.Fatalf("notif got %v", m)
	}
	if _, m := post(t, c, informBody(t, stats, testKey)); m["_type"] != "reboot" {
		t.Fatalf("want reboot, got %v", m)
	}
	if _, m := post(t, c, informBody(t, stats, testKey)); m["_type"] != "noop" {
		t.Fatalf("after reboot want noop, got %v", m)
	}
}

func TestMemWatchOffAndValidation(t *testing.T) {
	c, st := setup(t, store.ModeManaged, fakeCfg{ver: "A"}, Options{AllowManaged: true})
	ctx := context.Background()
	now := time.Date(2026, 11, 6, 4, 0, 0, 0, time.Local)
	memSamples(t, st, testMAC.String(), now, 97, 26*24*time.Hour)
	if err := c.MemWatchSet(ctx, MemWatch{Mode: MemWatchOff, WarnPct: 85, RebootPct: 90}); err != nil {
		t.Fatal(err)
	}
	c.memTick(ctx, now)
	if eventCount(t, st, "memory high") != 0 {
		t.Fatal("off must not warn")
	}
	for _, bad := range []MemWatch{{Mode: "x", WarnPct: 85, RebootPct: 90}, {Mode: MemWatchWarn, WarnPct: 99, RebootPct: 99.5},
		{Mode: MemWatchWarn, WarnPct: 85, RebootPct: 80}, {Mode: MemWatchWarn, WarnPct: 40, RebootPct: 90}} {
		if c.MemWatchSet(ctx, bad) == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	// Gaps in the data don't count as an hour above the level.
	c.MemWatchSet(ctx, MemWatch{Mode: MemWatchWarn, WarnPct: 85, RebootPct: 90})
	c2, st2 := setup(t, store.ModeManaged, nil, Options{})
	for i := 0; i < 20; i++ {
		st2.AddAPSample(ctx, &store.APSample{TS: now.Add(-time.Duration(i) * time.Minute).Unix(), APMAC: testMAC.String(), Mem: 97, Uptime: 9999})
	}
	c2.memTick(ctx, now)
	if eventCount(t, st2, "memory high") != 0 {
		t.Fatal("20 minutes of samples must not count as an hour")
	}
}

func TestMemTrend(t *testing.T) {
	now := int64(1_800_000_000)
	var ss []*store.APSample
	boot := now - 13*3600
	for ts := boot + 60; ts <= now; ts += 60 {
		mem := 40.0 + float64(ts-boot)/86400*1.0 // +1 %/day
		if ts-boot < 3600 {
			mem += 5 // warm-up noise in the first hour, ignored
		}
		ss = append(ss, &store.APSample{TS: ts, Mem: mem, Uptime: ts - boot})
	}
	tr := memTrend(ss, 800<<20, 90)
	if tr == nil || math.Abs(tr.PctPerDay-1) > 0.01 || math.Abs(tr.MBPerDay-8) > 0.1 || tr.Hours < 11.9 {
		t.Fatalf("trend %+v", tr)
	}
	if math.Abs(tr.DaysToReboot-(90-ss[len(ss)-1].Mem)) > 0.1 {
		t.Fatalf("days to reboot %v", tr.DaysToReboot)
	}
	if memTrend(ss[len(ss)-120:], 0, 90) != nil {
		t.Fatal("two hours is too short for a trend")
	}
}

func TestRebootWindow(t *testing.T) {
	for hm, want := range map[[2]int]bool{{3, 29}: false, {3, 30}: true, {4, 59}: true, {5, 0}: false, {15, 0}: false} {
		if got := inRebootWindow(time.Date(2026, 11, 6, hm[0], hm[1], 0, 0, time.UTC)); got != want {
			t.Errorf("%02d:%02d got %v", hm[0], hm[1], got)
		}
	}
}
