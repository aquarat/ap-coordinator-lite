// Package syslogd receives the APs' remote syslog (UDP 5514) and keeps it
// in its own SQLite file for a fixed time (14 days by default).
//
// Wire format, verified 2026-11-05 on U7 Pro Max firmware 8.7.11.19419
// (docs/syslog.md): one line per datagram, AES-256-GCM with the device's
// syslog_key behind a 29-byte cleartext header that names the device by
// hash_id. Plaintext datagrams (devices without the encryption capability)
// are accepted too, mapped by source IP.
package syslogd

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

const (
	magic     = 0xABCDDCBA
	headerLen = 29
	tagLen    = 16
)

// Device is what the receiver needs to know about an AP.
type Device struct {
	MAC, Name, IP string
	HashID        string // 16 lower-case hex
	Key           []byte // 32 bytes (syslog_key)
}

// Devices returns the current device list; called at most once a minute
// and whenever a datagram names an unknown hash_id.
type Devices func(ctx context.Context) ([]Device, error)

type Entry struct {
	TS        int64 // receive time, unix ms
	APMAC     string
	Host      string
	Facility  int
	Severity  int
	Program   string
	PID       int
	ClientMAC string
	Msg       string
	Raw       string // the whole line, for anything the parser misses
}

// ---- decoding ----

var ErrNotEncrypted = errors.New("syslogd: not an encrypted datagram")

// HashID returns the device hash_id of an encrypted datagram.
func HashID(b []byte) (string, error) {
	if len(b) < headerLen+tagLen || binary.BigEndian.Uint32(b) != magic || b[4] != 1 || binary.BigEndian.Uint32(b[5:9]) != 1 {
		return "", ErrNotEncrypted
	}
	return hex.EncodeToString(b[9:17]), nil
}

// Decrypt opens an encrypted datagram with the device's syslog key.
func Decrypt(b, key []byte) (string, error) {
	if _, err := HashID(b); err != nil {
		return "", err
	}
	blk, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(blk)
	if err != nil {
		return "", err
	}
	pt, err := gcm.Open(nil, b[17:headerLen], b[headerLen:], b[:headerLen])
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(pt)), nil
}

// Encrypt builds a datagram the way the AP does (tests and tooling).
func Encrypt(line string, hashID string, key, nonce []byte) ([]byte, error) {
	h, err := hex.DecodeString(hashID)
	if err != nil || len(h) != 8 || len(nonce) != 12 {
		return nil, fmt.Errorf("syslogd: bad hash id or nonce")
	}
	hdr := make([]byte, headerLen)
	binary.BigEndian.PutUint32(hdr, magic)
	hdr[4] = 1
	binary.BigEndian.PutUint32(hdr[5:9], 1)
	copy(hdr[9:17], h)
	copy(hdr[17:], nonce)
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(blk)
	if err != nil {
		return nil, err
	}
	return gcm.Seal(hdr, nonce, []byte(line), hdr), nil
}

// <PRI>Mmm dd hh:mm:ss HOST PREFIX: TAG[PID]: MSG   (PREFIX = mac,model-version)
var lineRE = regexp.MustCompile(`^<(\d{1,3})>(?:[A-Z][a-z]{2} [ \d]\d \d\d:\d\d:\d\d )?(\S+)(?: [0-9a-f]{12},\S+:)? ?(?:([^\s:\[]*)(?:\[(\d+)\])?: )?(.*)$`)

var macRE = regexp.MustCompile(`(?i)\b[0-9a-f]{2}(?::[0-9a-f]{2}){5}\b`)

// Parse splits a syslog line. infraPrefixes are the middle three octets
// ("2a:6f:00") of the site's AP MACs: BSSIDs share them, so a MAC with one
// of those is never taken as the client.
func Parse(line string, infraPrefixes map[string]bool) Entry {
	e := Entry{Raw: line, Msg: line, Facility: -1, Severity: -1}
	m := lineRE.FindStringSubmatch(line)
	if m != nil {
		if pri, err := strconv.Atoi(m[1]); err == nil {
			e.Facility, e.Severity = pri/8, pri%8
		}
		e.Host, e.Program, e.Msg = m[2], m[3], m[5]
		e.PID, _ = strconv.Atoi(m[4])
	}
	for _, mac := range macRE.FindAllString(e.Msg, -1) {
		mac = strings.ToLower(mac)
		if !infraPrefixes[mac[3:11]] {
			e.ClientMAC = mac
			break
		}
	}
	return e
}

var severities = []string{"emerg", "alert", "crit", "err", "warning", "notice", "info", "debug"}

func SeverityName(n int) string {
	if n >= 0 && n < len(severities) {
		return severities[n]
	}
	return ""
}

var facilities = map[int]string{0: "kern", 1: "user", 2: "mail", 3: "daemon", 4: "auth", 5: "syslog", 6: "lpr",
	9: "cron", 10: "authpriv", 16: "local0", 17: "local1", 18: "local2", 19: "local3", 20: "local4", 21: "local5", 22: "local6", 23: "local7"}

func FacilityName(n int) string { return facilities[n] }

// ---- storage ----

const schema = `
CREATE TABLE IF NOT EXISTS logs (
	id         INTEGER PRIMARY KEY,
	ts         INTEGER NOT NULL,          -- receive time, unix ms
	ap_mac     TEXT NOT NULL DEFAULT '',
	host       TEXT NOT NULL DEFAULT '',
	facility   INTEGER NOT NULL DEFAULT -1,
	severity   INTEGER NOT NULL DEFAULT -1,
	program    TEXT NOT NULL DEFAULT '',
	pid        INTEGER NOT NULL DEFAULT 0,
	client_mac TEXT NOT NULL DEFAULT '',  -- first non-infrastructure MAC in the message
	msg        TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS logs_ts ON logs(ts);
CREATE INDEX IF NOT EXISTS logs_client ON logs(client_mac, ts);
`

// Store is the log database: one writer, a read-only pool for queries.
type Store struct {
	W, R *sql.DB
}

func OpenStore(path string) (*Store, error) {
	w, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(5000)&_pragma=auto_vacuum(INCREMENTAL)")
	if err != nil {
		return nil, err
	}
	w.SetMaxOpenConns(1)
	if _, err := w.Exec(schema); err != nil {
		w.Close()
		return nil, fmt.Errorf("syslogd: schema: %w", err)
	}
	r, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=busy_timeout(5000)&_pragma=query_only(1)")
	if err != nil {
		w.Close()
		return nil, err
	}
	r.SetMaxOpenConns(4)
	return &Store{W: w, R: r}, nil
}

func (s *Store) Close() error {
	s.R.Close()
	return s.W.Close()
}

func (s *Store) Insert(ctx context.Context, es []Entry) error {
	if len(es) == 0 {
		return nil
	}
	tx, err := s.W.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	st, err := tx.PrepareContext(ctx, `INSERT INTO logs(ts, ap_mac, host, facility, severity, program, pid, client_mac, msg) VALUES(?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer st.Close()
	for _, e := range es {
		if _, err := st.ExecContext(ctx, e.TS, e.APMAC, e.Host, e.Facility, e.Severity, e.Program, e.PID, e.ClientMAC, e.Msg); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Prune deletes entries older than keep and returns freed pages to the OS
// a bit at a time.
func (s *Store) Prune(ctx context.Context, now time.Time, keep time.Duration) (int64, error) {
	res, err := s.W.ExecContext(ctx, `DELETE FROM logs WHERE ts<?`, now.Add(-keep).UnixMilli())
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	s.W.ExecContext(ctx, `PRAGMA incremental_vacuum(2000)`)
	return n, nil
}

// ---- receiver ----

type Stats struct {
	Received    uint64            `json:"received"`
	Stored      uint64            `json:"stored"`
	Undecodable uint64            `json:"undecodable"`
	Unknown     uint64            `json:"unknown_device"`
	LastAt      time.Time         `json:"last_at"`
	PerAP       map[string]uint64 `json:"per_ap"`
}

type Server struct {
	st      *Store
	devices Devices
	log     *slog.Logger

	mu        sync.Mutex
	byHash    map[string]Device
	byIP      map[string]Device
	infra     map[string]bool
	refreshed time.Time
	stats     Stats
	pending   []Entry
}

func New(st *Store, devices Devices, log *slog.Logger) *Server {
	return &Server{st: st, devices: devices, log: log, stats: Stats{PerAP: map[string]uint64{}}}
}

func (s *Server) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.stats
	out.PerAP = map[string]uint64{}
	for k, v := range s.stats.PerAP {
		out.PerAP[k] = v
	}
	return out
}

func (s *Server) refresh(ctx context.Context, force bool) {
	s.mu.Lock()
	stale := force && time.Since(s.refreshed) > 10*time.Second || time.Since(s.refreshed) > time.Minute
	s.mu.Unlock()
	if !stale {
		return
	}
	devs, err := s.devices(ctx)
	if err != nil {
		s.log.Warn("syslog: device list", "err", err)
		return
	}
	byHash, byIP, infra := map[string]Device{}, map[string]Device{}, map[string]bool{}
	for _, d := range devs {
		if d.HashID != "" {
			byHash[d.HashID] = d
		}
		if d.IP != "" {
			byIP[d.IP] = d
		}
		if len(d.MAC) == 17 {
			infra[d.MAC[3:11]] = true
		}
	}
	s.mu.Lock()
	s.byHash, s.byIP, s.infra, s.refreshed = byHash, byIP, infra, time.Now()
	s.mu.Unlock()
}

// Handle decodes one datagram from src and queues it for storage.
func (s *Server) Handle(ctx context.Context, b []byte, src string) error {
	s.mu.Lock()
	s.stats.Received++
	s.stats.LastAt = time.Now()
	s.mu.Unlock()
	var dev Device
	var line string
	if hash, err := HashID(b); err == nil {
		s.refresh(ctx, false)
		s.mu.Lock()
		d, ok := s.byHash[hash]
		s.mu.Unlock()
		if !ok {
			s.refresh(ctx, true)
			s.mu.Lock()
			d, ok = s.byHash[hash]
			s.mu.Unlock()
		}
		if !ok || len(d.Key) != 32 {
			s.mu.Lock()
			s.stats.Unknown++
			s.mu.Unlock()
			return fmt.Errorf("syslog: unknown device hash %s from %s", hash, src)
		}
		if line, err = Decrypt(b, d.Key); err != nil {
			s.mu.Lock()
			s.stats.Undecodable++
			s.mu.Unlock()
			return fmt.Errorf("syslog: decrypt from %s (%s): %w", d.Name, src, err)
		}
		dev = d
	} else {
		s.refresh(ctx, false)
		host, _, _ := net.SplitHostPort(src)
		s.mu.Lock()
		d, ok := s.byIP[host]
		s.mu.Unlock()
		if !ok {
			s.mu.Lock()
			s.stats.Unknown++
			s.mu.Unlock()
			return fmt.Errorf("syslog: plaintext datagram from unknown %s", src)
		}
		dev, line = d, strings.TrimSpace(string(b))
	}
	s.mu.Lock()
	e := Parse(line, s.infra)
	e.TS, e.APMAC = time.Now().UnixMilli(), dev.MAC
	s.pending = append(s.pending, e)
	s.stats.PerAP[dev.MAC]++
	s.mu.Unlock()
	return nil
}

func (s *Server) flush(ctx context.Context) {
	s.mu.Lock()
	batch := s.pending
	s.pending = nil
	s.mu.Unlock()
	if err := s.st.Insert(ctx, batch); err != nil {
		s.log.Warn("syslog: store", "err", err, "lost", len(batch))
		return
	}
	s.mu.Lock()
	s.stats.Stored += uint64(len(batch))
	s.mu.Unlock()
}

// Run listens on addr until ctx ends, storing in batches every second and
// pruning entries older than keep every hour.
func (s *Server) Run(ctx context.Context, addr string, keep time.Duration) error {
	pc, err := net.ListenPacket("udp", addr)
	if err != nil {
		return err
	}
	s.log.Info("listening", "addr", addr, "proto", "udp", "what", "syslog")
	go func() {
		<-ctx.Done()
		pc.Close()
	}()
	go func() {
		flush := time.NewTicker(time.Second)
		prune := time.NewTicker(time.Hour)
		defer flush.Stop()
		defer prune.Stop()
		s.prune(ctx, keep)
		for {
			select {
			case <-ctx.Done():
				s.flush(context.Background())
				return
			case <-flush.C:
				s.flush(ctx)
			case <-prune.C:
				s.prune(ctx, keep)
			}
		}
	}()
	buf := make([]byte, 64*1024)
	var lastWarn time.Time
	for {
		n, src, err := pc.ReadFrom(buf)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		if err := s.Handle(ctx, append([]byte(nil), buf[:n]...), src.String()); err != nil && time.Since(lastWarn) > time.Minute {
			s.log.Warn("syslog", "err", err)
			lastWarn = time.Now()
		}
	}
}

func (s *Server) prune(ctx context.Context, keep time.Duration) {
	if n, err := s.st.Prune(ctx, time.Now(), keep); err != nil {
		s.log.Warn("syslog: prune", "err", err)
	} else if n > 0 {
		s.log.Info("syslog: pruned", "rows", n)
	}
}
