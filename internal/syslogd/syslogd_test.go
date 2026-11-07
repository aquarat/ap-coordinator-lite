package syslogd

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/gopacket"
	"github.com/google/gopacket/layers"
	"github.com/google/gopacket/pcapgo"
)

var key = func() []byte { b, _ := hex.DecodeString(strings.Repeat("0123456789abcdef", 4)); return b }()

func TestRoundTripAndStore(t *testing.T) {
	line := `<14>Nov  5 13:40:17 U7Downstairs 942a6f0020aa,U7-Pro-Max-8.7.11+19419: hostapd[5850]: wifi0ap1: STA 11:22:33:44:55:66 WPA: UBNT_ROAM received: STA roamed to peer AP 9e:2a:6f:00:10:30`
	b, err := Encrypt(line, "0123456789abcd02", key, make([]byte, 12))
	if err != nil {
		t.Fatal(err)
	}
	if len(b) != len(line)+45 {
		t.Fatalf("overhead %d", len(b)-len(line))
	}
	st, err := OpenStore(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	devs := func(context.Context) ([]Device, error) {
		return []Device{{MAC: "94:2a:6f:00:20:aa", Name: "U7 Downstairs", HashID: "0123456789abcd02", Key: key}}, nil
	}
	s := New(st, devs, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx := context.Background()
	if err := s.Handle(ctx, b, "192.168.1.187:5000"); err != nil {
		t.Fatal(err)
	}
	b[len(b)-1] ^= 1
	if err := s.Handle(ctx, b, "192.168.1.187:5000"); err == nil {
		t.Fatal("tampered datagram accepted")
	}
	s.flush(ctx)
	var prog, client, msg, ap string
	var sev, fac int
	if err := st.R.QueryRow(`SELECT program, client_mac, msg, ap_mac, severity, facility FROM logs`).Scan(&prog, &client, &msg, &ap, &sev, &fac); err != nil {
		t.Fatal(err)
	}
	if prog != "hostapd" || client != "11:22:33:44:55:66" || ap != "94:2a:6f:00:20:aa" || sev != 6 || fac != 1 || !strings.HasPrefix(msg, "wifi0ap1: STA") {
		t.Fatalf("got %q %q %q %q %d %d", prog, client, msg, ap, sev, fac)
	}
	if st := s.Stats(); st.Received != 2 || st.Stored != 1 || st.Undecodable != 1 {
		t.Fatalf("stats %+v", st)
	}
}

func TestParse(t *testing.T) {
	infra := map[string]bool{"2a:6f:00": true}
	for _, c := range []struct {
		line, prog, msg, client string
		pid, sev                int
	}{
		{`<6>Nov  5 13:40:35 U7Upstairs 942a6f00102e,U7-Pro-Max-8.7.11+19419: kernel: wlan: [0:I:ANY] vap-1(wifi0ap1): [aa:bb:cc:dd:ee:01]ieee80211_recv_asreq: deny`, "kernel", "wlan: [0:I:ANY] vap-1(wifi0ap1): [aa:bb:cc:dd:ee:01]ieee80211_recv_asreq: deny", "aa:bb:cc:dd:ee:01", 0, 6},
		{`<14>Nov  5 13:40:14 U7Upstairs 942a6f00102e,U7-Pro-Max-8.7.11+19419: mcad[5894]: x(): bssid=9e:2a:6f:00:10:2f radio=wifi1 sta=dc:e5:5b:00:00:08 signal=-53`, "mcad", "x(): bssid=9e:2a:6f:00:10:2f radio=wifi1 sta=dc:e5:5b:00:00:08 signal=-53", "dc:e5:5b:00:00:08", 5894, 6},
		{`<13>Nov  5 12:41:22 U7Upstairs 942a6f00102e,U7-Pro-Max-8.7.11+19419: : Binding to interface 'br0'`, "", "Binding to interface 'br0'", "", 0, 5},
		{`not syslog at all`, "", "not syslog at all", "", 0, -1},
	} {
		e := Parse(c.line, infra)
		if e.Program != c.prog || e.Msg != c.msg || e.ClientMAC != c.client || e.PID != c.pid || e.Severity != c.sev {
			t.Errorf("%q:\n got prog=%q pid=%d sev=%d client=%q msg=%q", c.line, e.Program, e.PID, e.Severity, e.ClientMAC, e.Msg)
		}
	}
}

// TestLiveCapture decrypts the 2026-11-05 capture (research/private, gitignored).
func TestLiveCapture(t *testing.T) {
	priv := filepath.Join("..", "..", "research", "private")
	f, err := os.Open(filepath.Join(priv, "syslog", "syslog-5514.pcap"))
	if err != nil {
		t.Skip("no private capture")
	}
	defer f.Close()
	raw, err := os.ReadFile(filepath.Join(priv, "mongo-fresh", "device.json"))
	if err != nil {
		t.Skip("no private device export")
	}
	var docs []map[string]any
	json.Unmarshal(raw, &docs)
	keys := map[string][]byte{}
	for _, d := range docs {
		k, _ := hex.DecodeString(d["syslog_key"].(string))
		keys[d["hash_id"].(string)] = k
	}
	r, err := pcapgo.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	src := gopacket.NewPacketSource(r, r.LinkType())
	n, parsed := 0, 0
	for p := range src.Packets() {
		u, ok := p.Layer(layers.LayerTypeUDP).(*layers.UDP)
		if !ok || u.DstPort != 5514 {
			continue
		}
		h, err := HashID(u.Payload)
		if err != nil {
			t.Fatalf("packet %d: %v", n, err)
		}
		line, err := Decrypt(u.Payload, keys[h])
		if err != nil {
			t.Fatalf("packet %d: %v", n, err)
		}
		if e := Parse(line, map[string]bool{"2a:6f:00": true}); e.Severity >= 0 && e.Host != "" {
			parsed++
		}
		n++
	}
	if n == 0 || parsed != n {
		t.Fatalf("decrypted %d, parsed %d", n, parsed)
	}
	t.Logf("decrypted and parsed %d/%d datagrams", parsed, n)
}
