package importer

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/aquarat/ap-coordinator-lite/internal/store"
)

// TestImportRealExport runs against the gitignored Mongo export in
// research/private/mongo when it exists (it contains secrets, so it is never
// committed); it is skipped elsewhere.
func TestImportRealExport(t *testing.T) {
	dir := filepath.Join("..", "..", "research", "private", "mongo")
	if _, err := os.Stat(filepath.Join(dir, "device.json")); err != nil {
		t.Skip("no private Mongo export")
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	res, err := FromDir(ctx, st, dir)
	if err != nil {
		t.Fatal(err)
	}
	if res.Devices != 2 || res.WLANs != 4 || res.Networks != 2 {
		t.Fatalf("unexpected counts: %+v", res)
	}
	d, err := st.Device(ctx, "94:2a:6f:00:10:2e")
	if err != nil || d == nil {
		t.Fatalf("upstairs AP missing: %v", err)
	}
	if len(d.AuthKey) != 32 || d.Mode != store.ModeProxy || d.Name != "U7 Upstairs" {
		t.Fatalf("device not imported correctly: name=%q mode=%q keylen=%d", d.Name, d.Mode, len(d.AuthKey))
	}
	if _, ok := d.Doc["radio_table_stats"]; ok {
		t.Fatal("volatile stats should be dropped")
	}
	c, _ := st.Client(ctx, "90:30:d6:00:00:04")
	if c == nil || c.FixedAPMAC != "94:2a:6f:00:20:aa" {
		t.Fatalf("lock-to-AP not imported: %+v", c)
	}
	// Re-import must keep the mode an operator chose.
	st.SetDeviceMode(ctx, d.MAC, store.ModeObserve)
	if _, err := FromDir(ctx, st, dir); err != nil {
		t.Fatal(err)
	}
	if d, _ = st.Device(ctx, d.MAC); d.Mode != store.ModeObserve {
		t.Fatalf("re-import reset mode to %q", d.Mode)
	}
}
