package controller

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/aquarat/ap-coordinator-lite/internal/store"
)

func TestIngestRF(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	dev := &store.Device{MAC: "94:2a:6f:00:10:2e", Name: "LR", Mode: store.ModeObserve, Doc: store.Doc{}}
	st.PutDevice(ctx, dev)
	c := New(st, nil, Options{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	inf := &Inform{Uptime: 1000}
	inf.RadioTable = []Radio{{Name: "wifi0", Radio: "ng", SpectrumTableTime: 600, // age: scanned 10 min ago
		SpectrumTable: []SpectrumEntry{{Channel: 1, Width: 20, Utilization: 19, Interference: -80}, {Channel: 6, Width: 20, Utilization: 25, Interference: -67}},
		ScanTable:     []ScanEntry{{BSSID: "64:7B:1E:00:00:09", ESSID: "NeighbourNet", Band: "ng", Channel: 11, Signal: -95}}}}
	inf.ScanRadioTable = []ScanRadio{{Name: "wifi3", ScanTable: []ScanEntry{
		{BSSID: "94:2a:6f:00:10:31", ESSID: "HomeNet6", Band: "6e", Channel: 53, Signal: -7, IsUniFi: true, Age: 19}}}}
	now := time.Unix(1_800_000_000, 0)
	c.ingestRF(ctx, dev, inf, now)
	inf.RadioTable[0].SpectrumTableTime = 662 // a minute later, the same scan has aged (plus jitter)
	c.ingestRF(ctx, dev, inf, now.Add(time.Minute))
	ns, _ := st.Neighbors(ctx, 0)
	if len(ns) != 2 {
		t.Fatalf("neighbors: %d", len(ns))
	}
	for _, n := range ns {
		if (n.ESSID == "HomeNet6") != n.Own {
			t.Errorf("%s own=%v", n.ESSID, n.Own)
		}
	}
	scans, _ := st.SpectrumScans(ctx, 0)
	if len(scans) != 1 || len(scans[0].Points) != 2 || scans[0].ScanTS != now.Unix()-600 {
		t.Fatalf("scans: %+v", scans)
	}
	inf.RadioTable[0].SpectrumTableTime = 5 // a new scan, 5 s old
	c.ingestRF(ctx, dev, inf, now.Add(2*time.Minute))
	if scans, _ = st.SpectrumScans(ctx, 0); len(scans) != 2 {
		t.Fatalf("new scan not stored: %d", len(scans))
	}
}

func TestQuickScanFlow(t *testing.T) {
	c, st := setup(t, store.ModeManaged, fakeCfg{ver: "A"}, Options{AllowManaged: true})
	ctx := context.Background()
	d, _ := st.Device(ctx, testMAC.String())
	p, _ := Desired(ctx, st, fakeCfg{ver: "A"}, d)
	inf := func(extra map[string]any) map[string]any {
		m := map[string]any{"mac": testMAC.String(), "cfgversion": p.CfgVersion, "vap_table": []any{}}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	post(t, c, informBody(t, inf(nil), testKey)) // just-connected setparam
	if err := c.RequestQuickScan(ctx, testMAC.String(), []string{"na", "ng"}, map[string]int{"na": 40, "ng": 33}, "tester"); err != nil {
		t.Fatal(err)
	}
	if err := c.RequestQuickScan(ctx, testMAC.String(), []string{"6e"}, nil, "tester"); err == nil {
		t.Fatal("second request while one is queued must be refused")
	}
	// Notifications never carry the command.
	if _, m := post(t, c, informBody(t, map[string]any{"mac": testMAC.String(), "inform_as_notif": true}, testKey)); m["_type"] != "noop" {
		t.Fatalf("notif got %v", m)
	}
	_, m := post(t, c, informBody(t, inf(nil), testKey))
	if m["_type"] != "cmd" || m["cmd"] != "quick-scan" || m["scan-band"] != float64(1) || m["scan-bw"] != float64(40) {
		t.Fatalf("want quick-scan 5 GHz/40, got %v", m)
	}
	// The next inform was built before the scan started: not done yet.
	if _, m := post(t, c, informBody(t, inf(nil), testKey)); m["_type"] != "noop" {
		t.Fatalf("during scan want noop, got %v", m)
	}
	// Progress event, then scanning, then finished: the queued 2.4 GHz scan follows.
	notif := map[string]any{"mac": testMAC.String(), "inform_as_notif": true, "notif_reason": "event",
		"notif_payload": map[string]any{"event_string": "EVT_AP_QuickScanEvent", "radio": "na", "channel": 36, "width": 40, "utilization": 5, "interference": -84}}
	post(t, c, informBody(t, notif, testKey))
	post(t, c, informBody(t, inf(map[string]any{"quickscan_scanning": true}), testKey))
	s := c.ScanStatusOf(testMAC.String())
	if s.Current == nil || len(s.Current.Progress) != 1 || s.Current.SawScanning.IsZero() {
		t.Fatalf("progress not tracked: %+v", s.Current)
	}
	_, m = post(t, c, informBody(t, inf(nil), testKey))
	if m["cmd"] != "quick-scan" || m["scan-band"] != float64(0) || m["scan-bw"] != float64(20) {
		t.Fatalf("want queued 2.4 GHz scan at a valid width (20), got %v", m)
	}
	s = c.ScanStatusOf(testMAC.String())
	if len(s.Last) != 1 || s.Last[0].Result != "done" || s.Current.Band != "ng" {
		t.Fatalf("state: %+v", s)
	}
	evs, _ := st.Events(ctx, "", 0, 10)
	found := false
	for _, e := range evs {
		found = found || e.Type == "rf scan"
	}
	if !found {
		t.Fatal("finished scan should be logged as an event")
	}
}

func TestQuickScanRefusedUnlessManaged(t *testing.T) {
	c, st := setup(t, store.ModeObserve, nil, Options{AllowManaged: true})
	if err := c.RequestQuickScan(context.Background(), testMAC.String(), []string{"na"}, nil, "x"); err == nil {
		t.Fatal("observe-mode AP must not be scanned")
	}
	_ = st
}

func TestNextScanSlot(t *testing.T) {
	loc := time.UTC
	at := func(h, m int) time.Time { return time.Date(2026, 11, 5, h, m, 0, 0, loc) }
	for _, c := range []struct {
		from  time.Time
		every int
		want  time.Time
	}{
		{at(15, 10), 24, time.Date(2026, 11, 6, 3, 0, 0, 0, loc)},
		{at(2, 59), 24, at(3, 0)},
		{at(3, 0), 24, time.Date(2026, 11, 6, 3, 0, 0, 0, loc)},
		{at(15, 10), 12, time.Date(2026, 11, 6, 3, 0, 0, 0, loc)},
		{at(14, 0), 12, at(15, 0)},
		{at(10, 0), 6, at(15, 0)},
		{at(22, 30), 6, time.Date(2026, 11, 6, 3, 0, 0, 0, loc)},
		{at(4, 0), 3, at(6, 0)},
		{at(23, 1), 3, time.Date(2026, 11, 6, 0, 0, 0, 0, loc)},
	} {
		if got := NextScanSlot(c.from, c.every); !got.Equal(c.want) {
			t.Errorf("from %s every %dh: got %s want %s", c.from.Format("15:04"), c.every, got, c.want)
		}
	}
}

func TestScheduleQueuesScans(t *testing.T) {
	c, st := setup(t, store.ModeManaged, fakeCfg{ver: "A"}, Options{AllowManaged: true})
	ctx := context.Background()
	c.scheduleTick(ctx, time.Now()) // off: nothing
	if s := c.ScanStatusOf(testMAC.String()); len(s.Queue) != 0 {
		t.Fatal("schedule off must not scan")
	}
	c.ScanScheduleSet(ctx, true, 3)
	c.scheduleTick(ctx, time.Now()) // just enabled: waits for the next slot
	if s := c.ScanStatusOf(testMAC.String()); len(s.Queue) != 0 {
		t.Fatal("enabling must not scan at once")
	}
	c.scheduleTick(ctx, time.Now().Add(3*time.Hour+time.Minute))
	if s := c.ScanStatusOf(testMAC.String()); len(s.Queue) != 3 || s.Queue[0].RequestedBy != "schedule" {
		t.Fatalf("want all three bands queued by the schedule, got %+v", s.Queue)
	}
	if sc := c.ScanScheduleGet(ctx); !sc.Enabled || sc.EveryHours != 3 || sc.LastRun == 0 {
		t.Fatalf("schedule state %+v", sc)
	}
	_ = st
}
