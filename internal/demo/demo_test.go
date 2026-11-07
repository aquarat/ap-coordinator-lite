package demo

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/aquarat/ap-coordinator-lite/internal/cfggen"
	"github.com/aquarat/ap-coordinator-lite/internal/controller"
	"github.com/aquarat/ap-coordinator-lite/internal/store"
)

// The demo must seed, simulate and leave both APs online with clients,
// and its site must render a config (the device page previews it).
func TestDemoSite(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "demo.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	ctl := controller.New(st, cfggen.New(st), controller.Options{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	sim := New(st, ctl)
	if err := sim.Seed(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := sim.Backfill(ctx, now.Add(-2*time.Hour), now, time.Minute); err != nil {
		t.Fatal(err)
	}
	devs, _ := st.Devices(ctx)
	if len(devs) != 2 {
		t.Fatalf("want 2 APs, got %d", len(devs))
	}
	for _, d := range devs {
		if d.LastInform == "" || time.Since(time.Unix(d.LastSeen, 0)) > 2*time.Minute {
			t.Errorf("%s not online", d.Name)
		}
		if ctl.APScore(d.MAC) < 0 {
			t.Errorf("%s has no score", d.Name)
		}
		if _, err := cfggen.New(st).Render(ctx, d, d.CfgVersion); err != nil {
			t.Errorf("%s: render: %v", d.Name, err)
		}
	}
	if n, _ := st.ClientSamples(ctx, "02:11:22:00:00:10", 0); len(n) == 0 {
		t.Error("no client samples")
	}
}
