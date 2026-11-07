package cfggen

import (
	"context"
	"flag"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/aquarat/ap-coordinator-lite/internal/importer"
	"github.com/aquarat/ap-coordinator-lite/internal/store"
)

// siteAPs are the two U7 Pro Max APs of the synthetic site in
// internal/demo/site (also used by -demo): a mongoexport of a UniFi Network
// Application 10.6.109 site with every identifier, name and secret replaced by a fake one. The
// structure is real: before it was anonymised, the generator reproduced the
// original APs' running /tmp/system.cfg line for line from it.
var siteAPs = map[string]string{
	"94:2a:6f:00:10:2e": "upstairs",
	"94:2a:6f:00:20:aa": "downstairs",
}

var update = flag.Bool("update", false, "rewrite testdata/golden from the current generator")

var secretKey = regexp.MustCompile(`(unifi\.key|users\.\d+\.password|psk|iapp_key|syslog\.remote\.key)`)

func redact(line string) string {
	if k, _, ok := strings.Cut(line, "="); ok && secretKey.MatchString(k) {
		return k + "=<redacted>"
	}
	return line
}

func importDir(t *testing.T, dir string) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if _, err := importer.FromDir(context.Background(), st, dir); err != nil {
		t.Fatal(err)
	}
	return st
}

func siteStore(t *testing.T) *store.Store { return importDir(t, filepath.Join("..", "demo", "site")) }

// diffLines reports the first differing lines of two configs.
func diffLines(t *testing.T, what, want, got string) {
	t.Helper()
	w := strings.Split(strings.TrimRight(want, "\n"), "\n")
	g := strings.Split(strings.TrimRight(got, "\n"), "\n")
	bad := 0
	for i := 0; i < max(len(w), len(g)); i++ {
		var a, b string
		if i < len(w) {
			a = w[i]
		}
		if i < len(g) {
			b = g[i]
		}
		if a != b {
			if bad < 15 {
				t.Errorf("%s line %d:\n  want %s\n  got  %s", what, i+1, redact(a), redact(b))
			}
			bad++
		}
	}
	if bad > 0 {
		t.Fatalf("%s: %d lines differ (want %d lines, got %d)", what, bad, len(w), len(g))
	}
}

// TestGoldenSite renders both APs of the synthetic site and compares the
// output with testdata/golden. A change to the generator that alters any
// line shows up here; if it is intended, run go test ./internal/cfggen
// -update and review the golden diff.
func TestGoldenSite(t *testing.T) {
	st := siteStore(t)
	ctx := context.Background()
	g := New(st)
	for mac, name := range siteAPs {
		t.Run(name, func(t *testing.T) {
			dev, err := st.Device(ctx, mac)
			if err != nil || dev == nil {
				t.Fatalf("device: %v", err)
			}
			p, err := g.Render(ctx, dev, dev.CfgVersion)
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range []struct{ ext, got string }{
				{"system.cfg", p.SystemCfg}, {"mgmt.cfg", p.MgmtCfg}, {"blocked_sta", p.BlockedSta},
			} {
				path := filepath.Join("testdata", "golden", name+"."+f.ext)
				if *update {
					os.MkdirAll(filepath.Dir(path), 0o755)
					if err := os.WriteFile(path, []byte(f.got), 0o644); err != nil {
						t.Fatal(err)
					}
					continue
				}
				want, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				diffLines(t, f.ext, string(want), f.got)
			}
		})
	}
}

// TestReproducesOwnAP checks the generator against real APs, for
// contributors bringing support for a new model or feature. Put a
// mongoexport of your controller in research/private/mongo and each AP's
// /tmp/system.cfg in research/private/ap/<mac>/system.cfg (research/private
// is gitignored; both contain secrets). Skipped when absent.
func TestReproducesOwnAP(t *testing.T) {
	private := filepath.Join("..", "..", "research", "private")
	if _, err := os.Stat(filepath.Join(private, "mongo", "site.json")); err != nil {
		t.Skip("no research/private/mongo export")
	}
	st := importDir(t, filepath.Join(private, "mongo"))
	ctx := context.Background()
	devs, err := st.Devices(ctx)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, dev := range devs {
		raw, err := os.ReadFile(filepath.Join(private, "ap", dev.MAC, "system.cfg"))
		if err != nil {
			continue
		}
		n++
		t.Run(dev.MAC, func(t *testing.T) {
			p, err := New(st).Render(ctx, dev, dev.CfgVersion)
			if err != nil {
				t.Fatal(err)
			}
			diffLines(t, "system.cfg", string(raw), p.SystemCfg)
		})
	}
	if n == 0 {
		t.Skip("no research/private/ap/<mac>/system.cfg files")
	}
}

// Rendering must be pure and deterministic, or a managed AP would be
// re-provisioned on every inform.
func TestRenderDeterministic(t *testing.T) {
	st := siteStore(t)
	ctx := context.Background()
	dev, _ := st.Device(ctx, "94:2a:6f:00:10:2e")
	g := New(st)
	a, err := g.Render(ctx, dev, "x")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		b, _ := g.Render(ctx, dev, "x")
		if a.SystemCfg != b.SystemCfg || a.MgmtCfg != b.MgmtCfg || a.BlockedSta != b.BlockedSta {
			t.Fatal("render is not deterministic")
		}
	}
}

func TestUnsupportedModelRefused(t *testing.T) {
	st := siteStore(t)
	ctx := context.Background()
	dev, _ := st.Device(ctx, "94:2a:6f:00:10:2e")
	dev.Doc["model"] = "U6LR"
	if _, err := New(st).Render(ctx, dev, "x"); err == nil {
		t.Fatal("unverified model must be refused")
	}
}

func TestJavaHashOrder(t *testing.T) {
	// Small ints hash to themselves: HashSet iterates in bucket order.
	got := intHashSet([]int{101, 5, 17, 5})
	want := []int{17, 101, 5} // buckets: 17&15=1, 101&15=5, 5&15=5 (insertion order within a bucket)
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v want %v", got, want)
		}
	}
	if javaStringHash("ab") != 97*31+98 {
		t.Fatal("string hash")
	}
}

// Adding a WLAN must not rename any existing interface, and once the new
// allocations are saved, rendering is stable.
func TestNewWLANKeepsExistingInterfaces(t *testing.T) {
	st := siteStore(t)
	ctx := context.Background()
	g := New(st)
	dev, _ := st.Device(ctx, "94:2a:6f:00:10:2e")
	before, err := g.Render(ctx, dev, "x")
	if err != nil {
		t.Fatal(err)
	}
	if before.ConfigMeta != nil {
		t.Fatal("no new allocations expected for the current config")
	}
	st.PutWLAN(ctx, store.Object{ID: "testwlan0000000000000000", Name: "guestnet", Doc: store.Doc{
		"_id": "testwlan0000000000000000", "name": "guestnet", "enabled": true, "security": "wpapsk",
		"wpa_mode": "wpa2", "x_passphrase": "correcthorse", "wlan_bands": []any{"5g"},
		"ap_group_ids": []any{"x"}, "networkconf_id": "660000000000000000000004", "pmf_mode": "disabled",
		"group_rekey": 0.0, "short_id": 5.0}})
	after, err := g.Render(ctx, dev, "x")
	if err != nil {
		t.Fatal(err)
	}
	if after.ConfigMeta == nil {
		t.Fatal("new WLAN should allocate new indices")
	}
	devname := regexp.MustCompile(`^(aaa|wireless)\.(\d+)\.devname=(\S+)$`)
	old := map[string]string{}
	for _, l := range strings.Split(before.SystemCfg, "\n") {
		if m := devname.FindStringSubmatch(l); m != nil {
			old[m[1]+"."+m[2]] = m[3]
		}
	}
	newSeen := false
	for _, l := range strings.Split(after.SystemCfg, "\n") {
		if m := devname.FindStringSubmatch(l); m != nil {
			if prev, ok := old[m[1]+"."+m[2]]; ok && prev != m[3] {
				t.Fatalf("%s.%s renamed %s -> %s", m[1], m[2], prev, m[3])
			}
			if !strings.Contains(before.SystemCfg, "devname="+m[3]+"\n") {
				newSeen = true
			}
		}
	}
	if !newSeen || !strings.Contains(after.SystemCfg, "ssid=guestnet") {
		t.Fatal("new WLAN not deployed on a new interface")
	}
	dev.Doc["config_meta"] = after.ConfigMeta
	st.PutDevice(ctx, dev)
	dev, _ = st.Device(ctx, dev.MAC)
	again, _ := g.Render(ctx, dev, "x")
	if again.ConfigMeta != nil {
		t.Fatalf("still allocating after save: %v", again.ConfigMeta)
	}
	if again.SystemCfg != after.SystemCfg {
		a, b := strings.Split(after.SystemCfg, "\n"), strings.Split(again.SystemCfg, "\n")
		for i := range a {
			if i >= len(b) || a[i] != b[i] {
				t.Fatalf("output changed after save at line %d: %q vs %q", i+1, redact(a[i]), redact(b[min(i, len(b)-1)]))
			}
		}
		t.Fatal("output changed after save")
	}
}

// Turning off the hidden Element adoption WLAN (setting element_adopt,
// added 2026-11-05) removes its VAPs and nothing else changes name.
func TestElementDisabled(t *testing.T) {
	st := siteStore(t)
	ctx := context.Background()
	g := New(st)
	for mac := range siteAPs {
		dev, _ := st.Device(ctx, mac)
		before, err := g.Render(ctx, dev, "x")
		if err != nil {
			t.Fatal(err)
		}
		set, _ := st.Setting(ctx, "element_adopt")
		set["enabled"] = false
		st.PutSetting(ctx, "element_adopt", set)
		after, err := g.Render(ctx, dev, "x")
		set["enabled"] = true
		st.PutSetting(ctx, "element_adopt", set)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(after.SystemCfg, "element-") || after.ConfigMeta != nil {
			t.Fatalf("%s: element still present or new allocations: %v", mac, after.ConfigMeta)
		}
		devname := regexp.MustCompile(`^(wireless\.\d+)\.devname=(\S+)$`)
		names := func(cfg string) map[string]string {
			m := map[string]string{}
			for _, l := range strings.Split(cfg, "\n") {
				if x := devname.FindStringSubmatch(l); x != nil {
					m[x[1]] = x[2]
				}
			}
			return m
		}
		b, a := names(before.SystemCfg), names(after.SystemCfg)
		for k, v := range a {
			if b[k] != v {
				t.Fatalf("%s: %s renamed %s -> %s", mac, k, b[k], v)
			}
		}
		t.Logf("%s: %d -> %d VAPs, %d -> %d lines", mac, len(b), len(a),
			strings.Count(before.SystemCfg, "\n"), strings.Count(after.SystemCfg, "\n"))
	}
}
