package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/aquarat/ap-coordinator-lite/internal/inform"
	"github.com/aquarat/ap-coordinator-lite/internal/store"
)

const testKey = "00112233445566778899aabbccddeeff"

var testMAC, _ = net.ParseMAC("94:2a:6f:00:00:01")

type fakeCfg struct{ ver string }

func (f fakeCfg) Render(ctx context.Context, d *store.Device, ver string) (*Provision, error) {
	return &Provision{MgmtCfg: "capability=notif\ncfgversion=" + ver + "\n", SystemCfg: "# system " + f.ver + "\n", BlockedSta: "", CfgVersion: ver}, nil
}

func setup(t *testing.T, mode string, cfg ConfigSource, opts Options) (*Controller, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.PutDevice(context.Background(), &store.Device{MAC: testMAC.String(), Name: "t", AuthKey: testKey, Adopted: true, Mode: mode}); err != nil {
		t.Fatal(err)
	}
	return New(st, cfg, opts, slog.New(slog.NewTextHandler(io.Discard, nil))), st
}

func informBody(t *testing.T, payload map[string]any, keyHex string) []byte {
	t.Helper()
	key, _ := inform.ParseKey(keyHex)
	b, _ := json.Marshal(payload)
	wire, err := inform.Encode(&inform.Packet{MAC: testMAC, Flags: inform.FlagEncrypted | inform.FlagAESGCM | inform.FlagZlibCompressed, Payload: b}, key)
	if err != nil {
		t.Fatal(err)
	}
	return wire
}

func post(t *testing.T, c *Controller, body []byte) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	c.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/inform", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		return rec, nil
	}
	key, _ := inform.ParseKey(testKey)
	p, err := inform.Decode(rec.Body.Bytes(), key)
	if err != nil {
		t.Fatalf("decode reply: %v", err)
	}
	if p.Flags != inform.FlagEncrypted|inform.FlagAESGCM {
		t.Fatalf("reply flags %#x, want 0x9 like the real controller", p.Flags)
	}
	var m map[string]any
	json.Unmarshal(p.Payload, &m)
	return rec, m
}

var fullInform = map[string]any{"mac": "94:2a:6f:00:00:01", "ip": "192.0.2.9", "cfgversion": "aaaa", "version": "8.7.11", "vap_table": []any{}}

func TestObserveAnswersNoop(t *testing.T) {
	c, st := setup(t, store.ModeObserve, nil, Options{})
	_, m := post(t, c, informBody(t, fullInform, testKey))
	iv, _ := m["interval"].(float64)
	if m["_type"] != "noop" || iv < 10 || iv > 14 || m["live_update"] != false || m["include_blocks"] == nil {
		t.Fatalf("got %v", m)
	}
	d, _ := st.Device(context.Background(), testMAC.String())
	if d.IP != "192.0.2.9" || d.ReportedCfgVersion != "aaaa" || d.LastInform == "" {
		t.Fatalf("inform not recorded: %+v", d)
	}
}

func TestNotifGetsBareNoop(t *testing.T) {
	c, _ := setup(t, store.ModeObserve, nil, Options{})
	n := map[string]any{"mac": "94:2a:6f:00:00:01", "inform_as_notif": true, "notif_reason": "event", "notif_payload": map[string]any{}}
	_, m := post(t, c, informBody(t, n, testKey))
	if len(m) != 2 || m["_type"] != "noop" || m["server_time_in_utc"] == nil {
		t.Fatalf("notification reply should be a bare noop, got %v", m)
	}
}
func TestProxyPassesThroughVerbatim(t *testing.T) {
	canned := []byte("TNBU-upstream-reply-bytes")
	var got []byte
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, _ = io.ReadAll(r.Body)
		w.Write(canned)
	}))
	defer up.Close()
	c, _ := setup(t, store.ModeProxy, nil, Options{Upstream: up.URL + "/inform"})
	body := informBody(t, fullInform, testKey)
	rec := httptest.NewRecorder()
	c.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/inform", bytes.NewReader(body)))
	if !bytes.Equal(rec.Body.Bytes(), canned) {
		t.Fatalf("reply not passed through: %q", rec.Body.Bytes())
	}
	if !bytes.Equal(got, body) {
		t.Fatal("request not forwarded verbatim")
	}
}

func TestProxyFallsBackAndBacksOff(t *testing.T) {
	calls := 0
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		http.Error(w, "down", http.StatusBadGateway)
	}))
	defer up.Close()
	c, _ := setup(t, store.ModeProxy, nil, Options{Upstream: up.URL + "/inform"})
	for i := 0; i < 3; i++ {
		if _, m := post(t, c, informBody(t, fullInform, testKey)); m["_type"] != "noop" {
			t.Fatalf("want local noop, got %v", m)
		}
	}
	if calls != 1 {
		t.Fatalf("upstream called %d times; back-off should limit it to 1", calls)
	}
}

func TestManagedProvisionsOnlyWhenStale(t *testing.T) {
	c, st := setup(t, store.ModeManaged, fakeCfg{ver: "A"}, Options{AllowManaged: true})
	_, m := post(t, c, informBody(t, fullInform, testKey)) // device reports aaaa
	ver, _ := m["cfgversion"].(string)
	if m["_type"] != "setparam" || len(ver) != 16 || m["system_cfg"] != "# system A\n" ||
		m["mgmt_cfg"] != "capability=notif\ncfgversion="+ver+"\n" || m["blocked_sta"] != "" {
		t.Fatalf("want full setparam, got %v", m)
	}
	d, _ := st.Device(context.Background(), testMAC.String())
	if d.CfgVersion != ver || d.CfgHash == "" {
		t.Fatalf("cfgversion not stored: %+v", d)
	}
	upToDate := map[string]any{"mac": "94:2a:6f:00:00:01", "cfgversion": ver, "vap_table": []any{}}
	if _, m := post(t, c, informBody(t, upToDate, testKey)); m["_type"] != "noop" {
		t.Fatalf("up-to-date device should get noop, got %v", m)
	}
	// Same content again: the cfgversion must not change (no provisioning loop).
	p, _ := Desired(context.Background(), st, fakeCfg{ver: "A"}, d)
	if p.CfgVersion != ver {
		t.Fatalf("cfgversion changed without a config change: %s -> %s", ver, p.CfgVersion)
	}
	// Changed content: new cfgversion.
	if p, _ := Desired(context.Background(), st, fakeCfg{ver: "B"}, d); p.CfgVersion == ver {
		t.Fatal("cfgversion should change when the config does")
	}
}

func TestManagedJustConnected(t *testing.T) {
	c, st := setup(t, store.ModeManaged, fakeCfg{ver: "A"}, Options{AllowManaged: true})
	d, _ := st.Device(context.Background(), testMAC.String())
	p, _ := Desired(context.Background(), st, fakeCfg{ver: "A"}, d)
	upToDate := map[string]any{"mac": "94:2a:6f:00:00:01", "cfgversion": p.CfgVersion, "vap_table": []any{}}
	_, m := post(t, c, informBody(t, upToDate, testKey))
	if m["_type"] != "setparam" || m["system_cfg"] != nil || m["interval"] == nil {
		t.Fatalf("first inform after start should get the just-connected setparam, got %v", m)
	}
	if _, m := post(t, c, informBody(t, upToDate, testKey)); m["_type"] != "noop" {
		t.Fatalf("then noop, got %v", m)
	}
}
func TestManagedSafetyCatch(t *testing.T) {
	c, _ := setup(t, store.ModeManaged, fakeCfg{ver: "bbbb"}, Options{AllowManaged: false})
	if _, m := post(t, c, informBody(t, fullInform, testKey)); m["_type"] != "noop" {
		t.Fatalf("managed without -allow-managed must noop, got %v", m)
	}
}

func TestUnknownAndResetDevices(t *testing.T) {
	c, _ := setup(t, store.ModeObserve, nil, Options{})
	other, _ := net.ParseMAC("94:2a:6f:00:00:99")
	key, _ := inform.ParseKey(inform.DefaultAuthKey)
	wire, _ := inform.Encode(&inform.Packet{MAC: other, Flags: inform.FlagEncrypted | inform.FlagAESGCM, Payload: []byte(`{"model":"U7PROMAX"}`)}, key)
	if rec, _ := post(t, c, wire); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown device: %d", rec.Code)
	}
	if len(c.PendingDevices()) != 1 {
		t.Fatal("default-key device should be listed as pending")
	}
	// Known device that was factory reset: informs with the default key.
	if rec, _ := post(t, c, informBody(t, fullInform, inform.DefaultAuthKey)); rec.Code != http.StatusNotFound {
		t.Fatalf("reset device: %d", rec.Code)
	}
}

func TestNotifBecomesEvent(t *testing.T) {
	c, st := setup(t, store.ModeObserve, nil, Options{})
	n := map[string]any{"mac": "94:2a:6f:00:00:01", "inform_as_notif": true, "notif_reason": "event",
		"notif_payload": map[string]any{"event_type": "dns timeout", "mac": "aa:bb:cc:dd:ee:ff", "dns_timeouts": "3", "vap": "wifi0ap6"}}
	post(t, c, informBody(t, n, testKey))
	evs, _ := st.Events(context.Background(), "aa:bb:cc:dd:ee:ff", 0, 10)
	if len(evs) != 1 || evs[0].Type != "dns timeout" {
		t.Fatalf("events: %+v", evs)
	}
	if _, dns, _ := c.recent.counts("aa:bb:cc:dd:ee:ff", time.Now()); dns != 1 {
		t.Fatal("recent event not counted")
	}
}

func TestAdoptionFlow(t *testing.T) {
	c, st := setup(t, store.ModeObserve, nil, Options{AllowAdoption: true})
	ctx := context.Background()
	newMAC, _ := net.ParseMAC("94:2a:6f:00:00:77")
	def, _ := inform.ParseKey(inform.DefaultAuthKey)
	send := func(key []byte, flags uint16) *httptest.ResponseRecorder {
		b, _ := json.Marshal(map[string]any{"mac": newMAC.String(), "model": "U7PROMAX", "ip": "192.0.2.77",
			"inform_url": "http://192.0.2.1:8080/inform", "default": true, "vap_table": []any{}})
		wire, _ := inform.Encode(&inform.Packet{MAC: newMAC, Flags: flags, Payload: b}, key)
		rec := httptest.NewRecorder()
		c.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/inform", bytes.NewReader(wire)))
		return rec
	}
	// 1. Unknown default-key device (CBC, as a reset AP may use): 404 + pending.
	if rec := send(def, inform.FlagEncrypted); rec.Code != 404 {
		t.Fatalf("step 1: %d", rec.Code)
	}
	// 2. Operator adopts.
	if err := c.StartAdoption(ctx, newMAC.String()); err != nil {
		t.Fatal(err)
	}
	dev, _ := st.Device(ctx, newMAC.String())
	// 3. Next default-key inform gets the authkey, CBC + default key.
	rec := send(def, inform.FlagEncrypted)
	p, err := inform.Decode(rec.Body.Bytes(), def)
	if rec.Code != 200 || err != nil || p.Flags != inform.FlagEncrypted {
		t.Fatalf("step 3: code %d err %v", rec.Code, err)
	}
	var m map[string]any
	json.Unmarshal(p.Payload, &m)
	mgmt, _ := m["mgmt_cfg"].(string)
	if m["_type"] != "setparam" || !bytes.Contains([]byte(mgmt), []byte("authkey="+dev.AuthKey+"\n")) ||
		!bytes.Contains([]byte(mgmt), []byte("use_aes_gcm=true\n")) || !bytes.Contains([]byte(mgmt), []byte("stun_url=stun://192.0.2.1:3478/\n")) {
		t.Fatalf("step 3 reply: %v", m)
	}
	// 4. Inform with the new key (GCM) completes adoption.
	nk, _ := inform.ParseKey(dev.AuthKey)
	if rec := send(nk, inform.FlagEncrypted|inform.FlagAESGCM); rec.Code != 200 {
		t.Fatalf("step 4: %d", rec.Code)
	}
	dev, _ = st.Device(ctx, newMAC.String())
	if !dev.Adopted || adopting(dev) || dev.Mode != store.ModeObserve {
		t.Fatalf("not adopted: %+v", dev)
	}
	// Afterwards the default key is refused.
	if rec := send(def, inform.FlagEncrypted); rec.Code != 404 {
		t.Fatalf("default key after adoption: %d", rec.Code)
	}
}
