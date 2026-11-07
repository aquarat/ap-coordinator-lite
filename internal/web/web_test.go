package web

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aquarat/ap-coordinator-lite/internal/cfggen"
	"github.com/aquarat/ap-coordinator-lite/internal/controller"
	"github.com/aquarat/ap-coordinator-lite/internal/store"
)

func testServer(t *testing.T) (*Server, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctl := controller.New(st, cfggen.New(st), controller.Options{}, log)
	s, err := New(st, ctl, cfggen.New(st), Options{DevUser: "tester"}, log)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	now := time.Now()
	st.PutDevice(ctx, &store.Device{MAC: "94:2a:6f:00:10:2e", Name: "U7 Upstairs", Model: "U7PROMAX", Mode: store.ModeProxy, Doc: store.Doc{}})
	for i, c := range []store.Client{
		{MAC: "aa:00:00:00:00:01", Name: "Kitchen tablet", LastSeen: now.Add(-2 * time.Hour).Unix(), LastIP: "192.168.1.20"},
		{MAC: "aa:00:00:00:00:02", Hostname: "printer", LastSeen: now.Add(-40 * 24 * time.Hour).Unix(), LastIP: "192.168.1.9"},
		{MAC: "aa:00:00:00:00:03", Name: "Bad actor", Blocked: true, LastSeen: now.Add(-50 * 24 * time.Hour).Unix()},
	} {
		c := c
		c.FirstSeen = now.Add(-time.Duration(i+60) * 24 * time.Hour).Unix()
		st.PutClient(ctx, &c)
	}
	st.ReplaceRouterLeases(ctx, []store.RouterLease{{MAC: "aa:00:00:00:00:02", Comment: "Office printer", Address: "192.168.1.9"}})
	for i := 0; i < 30; i++ {
		typ := "dns timeout"
		if i%3 == 0 {
			typ = "association"
		}
		st.AddEvent(ctx, &store.Event{TS: now.Add(-time.Duration(i) * time.Minute).UnixMilli(), APMAC: "94:2a:6f:00:10:2e",
			ClientMAC: "aa:00:00:00:00:01", Type: typ, VAP: "wifi1ap7", ESSID: "HomeNet", Detail: store.Doc{"dns_timeouts": "2"}})
	}
	st.AddEvent(ctx, &store.Event{TS: now.Add(-3 * 24 * time.Hour).UnixMilli(), APMAC: "94:2a:6f:00:10:2e", ClientMAC: "aa:00:00:00:00:02",
		Type: "failure", VAP: "wifi0ap6", ESSID: "HomeNet", Detail: store.Doc{"auth_rssi": "-71"}})
	return s, st
}

func get(t *testing.T, h http.Handler, path string, hdr ...string) (int, string) {
	t.Helper()
	r := httptest.NewRequest("GET", path, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		r.Header.Set(hdr[i], hdr[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Code, w.Body.String()
}

func TestClientsTableStatePersists(t *testing.T) {
	s, _ := testServer(t)
	// Default: offline hidden, blocked shown.
	code, body := get(t, s, "/clients")
	if code != 200 || !strings.Contains(body, "Bad actor") || strings.Contains(body, "Kitchen tablet") {
		t.Fatalf("default view: %d\n%s", code, body)
	}
	// Show all offline, sort by IP descending, only two columns, search.
	q := url.Values{"t": {"1"}, "sort": {"ip"}, "desc": {"1"}, "o.offline": {"all"}, "o.blocked": {"show"},
		"col": {"name", "ip", "router_comment"}, "q": {"192.168"}}
	code, body = get(t, s, "/clients?"+q.Encode())
	if code != 200 {
		t.Fatal(code)
	}
	if i, j := strings.Index(body, "192.168.1.20"), strings.Index(body, "192.168.1.9"); i < 0 || j < 0 || i > j {
		t.Fatalf("IP sort descending (numeric): %d %d", i, j)
	}
	if !strings.Contains(body, "Office printer") || strings.Contains(body, ">MAC<") {
		t.Fatal("router comment as name / column choice not applied")
	}
	// A plain reload restores the saved state.
	_, again := get(t, s, "/clients")
	if !strings.Contains(again, "Kitchen tablet") || !strings.Contains(again, `value="192.168"`) {
		t.Fatal("state not restored from the server")
	}
	// Partial render is the table only.
	_, part := get(t, s, "/clients?partial=1")
	if strings.Contains(part, "<html") || !strings.Contains(part, `<table class="data">`) {
		t.Fatal("partial should be the table body only")
	}
	_, reset := get(t, s, "/clients?reset=1")
	if strings.Contains(reset, "Kitchen tablet") {
		t.Fatal("reset should restore defaults")
	}
}

func TestEventsSQLFilters(t *testing.T) {
	s, _ := testServer(t)
	q := url.Values{"t": {"1"}, "sort": {"time"}, "desc": {"1"}, "o.range": {"7d"}, "filters": {"on"},
		"f.type": {"=failure"}, "col": {"time", "type", "client", "rssi"}}
	code, body := get(t, s, "/events?"+q.Encode())
	if code != 200 || !strings.Contains(body, "Office printer") || strings.Contains(body, "Kitchen tablet") || !strings.Contains(body, "-71") {
		t.Fatalf("type filter: %d\n%s", code, body)
	}
	q.Set("f.type", "!dns")
	q.Set("o.range", "1h")
	_, body = get(t, s, "/events?"+q.Encode())
	if strings.Contains(body, "dns timeout</") || !strings.Contains(body, "10 rows") {
		t.Fatalf("negated filter over 1h: want the 10 associations\n%s", body)
	}
	q.Set("f.type", "")
	q.Set("f.time", "<10m")
	_, body = get(t, s, "/events?"+q.Encode())
	if !strings.Contains(body, "10 rows") {
		i := strings.Index(body, "tbl-foot")
		t.Fatalf("time filter <10m: want 10 rows: %s", body[i:min(len(body), i+300)])
	}
}

func TestAPIKeys(t *testing.T) {
	s, st := testServer(t)
	lan := s.APIHandler()
	if code, _ := get(t, lan, "/api/v1/clients"); code != 401 {
		t.Fatalf("no key: %d", code)
	}
	key, err := st.CreateAPIKey(context.Background(), "test", "tester")
	if err != nil {
		t.Fatal(err)
	}
	code, body := get(t, lan, "/api/v1/clients?offline=all", "Authorization", "Bearer "+key)
	var rows []map[string]any
	if code != 200 || json.Unmarshal([]byte(body), &rows) != nil || len(rows) != 3 {
		t.Fatalf("clients: %d %s", code, body)
	}
	code, body = get(t, lan, "/api/v1/events?since=7d&type=failure", "Authorization", "Bearer "+key)
	if code != 200 || !strings.Contains(body, `"total": 1`) {
		t.Fatalf("events: %d %s", code, body)
	}
	// Through the UI handler the bearer key works too, and so does the session.
	if code, _ := get(t, s, "/api/v1/status", "Authorization", "Bearer "+key); code != 200 {
		t.Fatalf("ui+key: %d", code)
	}
	if code, _ := get(t, s, "/api/v1/devices"); code != 200 {
		t.Fatalf("ui session: %d", code)
	}
	r := httptest.NewRequest("POST", "/api/v1/clients", nil)
	r.Header.Set("Authorization", "Bearer "+key)
	w := httptest.NewRecorder()
	lan.ServeHTTP(w, r)
	if w.Code != 405 {
		t.Fatalf("POST should be refused: %d", w.Code)
	}
	keys, _ := st.APIKeys(context.Background())
	st.RevokeAPIKey(context.Background(), keys[0].ID)
	if code, _ := get(t, lan, "/api/v1/clients", "Authorization", "Bearer "+key); code != 401 {
		t.Fatalf("revoked key accepted: %d", code)
	}
	if code, _ := get(t, lan, "/api/v1/clients", "Authorization", "Bearer apc_nonsense"); code != 401 {
		t.Fatal("bad key accepted")
	}
}

func TestRedact(t *testing.T) {
	out := redact(map[string]any{"x_passphrase": "s", "name": "n", "hash_id": "h", "nested": []any{map[string]any{"authkey": "k"}}}).(map[string]any)
	if out["x_passphrase"] != "<redacted>" || out["name"] != "n" || out["hash_id"] != "h" ||
		out["nested"].([]any)[0].(map[string]any)["authkey"] != "<redacted>" {
		t.Fatalf("%v", out)
	}
}

func TestFilterParsing(t *testing.T) {
	num := &Col{Kind: KNum}
	for f, want := range map[string]bool{">-70": true, ">-60": false, "<-70": false, "-70..-60": true, "!-65": false, "=-65": true, "<=-65": true} {
		if got := parseFilter(num, f).matchCell(num, numCell(-65, "-65 dBm"), time.Now()); got != want {
			t.Errorf("%q on -65: got %v", f, got)
		}
	}
	tm := &Col{Kind: KTime}
	c := timeCell(time.Now().Add(-2*time.Hour).Unix(), false)
	if !parseFilter(tm, ">1h").matchCell(tm, c, time.Now()) || parseFilter(tm, "<1h").matchCell(tm, c, time.Now()) {
		t.Error("time filters")
	}
	txt := &Col{}
	if !parseFilter(txt, "UPSTAIRS").matchCell(txt, textCell("U7 Upstairs"), time.Now()) ||
		parseFilter(txt, "=upstairs").matchCell(txt, textCell("U7 Upstairs"), time.Now()) {
		t.Error("text filters")
	}
}
