// Package store is ap-coordinator-lite's SQLite persistence.
//
// Configuration objects (WLANs, networks, site settings) are stored as JSON
// documents that keep the UniFi controller's own field names. That keeps the
// config generator a direct translation of the controller's logic (see
// docs/system-cfg.md) and lets an import from the old controller be lossless.
// Time series are plain columns, sampled at most once a minute per object.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

type Store struct {
	DB *sql.DB // the single writer
	RO *sql.DB // read-only pool for UI tables and the API (nil for in-memory databases)
}

const schema = `
CREATE TABLE IF NOT EXISTS settings (
	key   TEXT PRIMARY KEY,          -- UniFi setting key: mgmt, country, locale, ntp, connectivity, element_adopt, ...
	doc   TEXT NOT NULL              -- JSON, UniFi field names
);

CREATE TABLE IF NOT EXISTS devices (
	mac            TEXT PRIMARY KEY, -- lower-case colon form
	name           TEXT NOT NULL DEFAULT '',
	model          TEXT NOT NULL DEFAULT '',
	authkey        TEXT NOT NULL DEFAULT '',  -- 32 hex; secret
	adopted        INTEGER NOT NULL DEFAULT 0,
	-- proxy:   forward informs to the upstream controller, answer noop if it is down
	-- observe: answer every inform with noop ourselves; never push config
	-- managed: we own the config: push mgmt_cfg/system_cfg when cfgversion differs
	mode           TEXT NOT NULL DEFAULT 'proxy',
	doc            TEXT NOT NULL DEFAULT '{}', -- UniFi device document (radio_table overrides, led, etc.)
	cfgversion     TEXT NOT NULL DEFAULT '',   -- what we last generated
	last_inform    TEXT NOT NULL DEFAULT '',   -- last full (non-notif) inform payload, JSON
	last_seen      INTEGER NOT NULL DEFAULT 0, -- unix seconds
	ip             TEXT NOT NULL DEFAULT '',
	version        TEXT NOT NULL DEFAULT '',
	reported_cfgversion TEXT NOT NULL DEFAULT '',
	cfghash        TEXT NOT NULL DEFAULT ''    -- hash of the generated config cfgversion refers to
);

CREATE TABLE IF NOT EXISTS wlans (
	id      TEXT PRIMARY KEY,        -- keeps the old controller's ObjectId hex when imported
	name    TEXT NOT NULL,
	doc     TEXT NOT NULL            -- UniFi wlanconf document
);

CREATE TABLE IF NOT EXISTS networks (
	id      TEXT PRIMARY KEY,
	name    TEXT NOT NULL,
	doc     TEXT NOT NULL            -- UniFi networkconf document
);

CREATE TABLE IF NOT EXISTS clients (
	mac          TEXT PRIMARY KEY,
	name         TEXT NOT NULL DEFAULT '',  -- owner-assigned alias
	hostname     TEXT NOT NULL DEFAULT '',
	note         TEXT NOT NULL DEFAULT '',
	fixed_ap_mac TEXT NOT NULL DEFAULT '',  -- lock to AP ("lock2ap"); '' = roam freely
	blocked      INTEGER NOT NULL DEFAULT 0,
	first_seen   INTEGER NOT NULL DEFAULT 0,
	last_seen    INTEGER NOT NULL DEFAULT 0,
	last_ip      TEXT NOT NULL DEFAULT '',
	last_ap_mac  TEXT NOT NULL DEFAULT '',
	last_essid   TEXT NOT NULL DEFAULT '',
	last_radio   TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS events (
	id          INTEGER PRIMARY KEY,
	ts          INTEGER NOT NULL,     -- unix ms
	ap_mac      TEXT NOT NULL,
	client_mac  TEXT NOT NULL DEFAULT '',
	type        TEXT NOT NULL,        -- association, failure, soft failure, dns timeout, disassociation, roam, ...
	vap         TEXT NOT NULL DEFAULT '',
	essid       TEXT NOT NULL DEFAULT '',
	detail      TEXT NOT NULL DEFAULT '{}'
);
CREATE INDEX IF NOT EXISTS events_ts ON events(ts);
CREATE INDEX IF NOT EXISTS events_client ON events(client_mac, ts);

CREATE TABLE IF NOT EXISTS client_samples (
	ts          INTEGER NOT NULL,     -- unix seconds, minute aligned
	client_mac  TEXT NOT NULL,
	ap_mac      TEXT NOT NULL,
	radio       TEXT NOT NULL,        -- ng / na / 6e
	essid       TEXT NOT NULL,
	signal      INTEGER,              -- dBm
	noise       INTEGER,
	tx_rate     INTEGER,              -- kbps
	rx_rate     INTEGER,
	tx_bytes    INTEGER,              -- counters (monotonic per association)
	rx_bytes    INTEGER,
	tx_packets  INTEGER,
	tx_retries  INTEGER,
	wifi_tx_attempts INTEGER,
	wifi_tx_dropped  INTEGER,
	ap_satisfaction  INTEGER,         -- the AP's own number, for comparison
	score       INTEGER,              -- ours, see docs/experience-score.md
	PRIMARY KEY (client_mac, ts)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS client_samples_ts ON client_samples(ts);

CREATE TABLE IF NOT EXISTS radio_samples (
	ts          INTEGER NOT NULL,
	ap_mac      TEXT NOT NULL,
	radio       TEXT NOT NULL,
	channel     INTEGER,
	bw          INTEGER,
	tx_power    INTEGER,
	num_sta     INTEGER,
	cu_total    INTEGER,              -- channel utilisation %, total
	cu_self_tx  INTEGER,
	cu_self_rx  INTEGER,
	cu_interf   INTEGER,
	noise       INTEGER,
	tx_packets  INTEGER,
	tx_retries  INTEGER,
	PRIMARY KEY (ap_mac, radio, ts)
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS ap_samples (
	ts          INTEGER NOT NULL,
	ap_mac      TEXT NOT NULL,
	cpu         REAL,
	mem         REAL,
	uptime      INTEGER,
	num_sta     INTEGER,
	eth_rx_bytes INTEGER,
	eth_tx_bytes INTEGER,
	temp_max    INTEGER,
	score       INTEGER,
	PRIMARY KEY (ap_mac, ts)
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS audit (
	id     INTEGER PRIMARY KEY,
	ts     INTEGER NOT NULL,
	user   TEXT NOT NULL,
	action TEXT NOT NULL,
	detail TEXT NOT NULL DEFAULT ''
);
`

// Open opens (creating if needed) the database at path.
func Open(path string) (*Store, error) {
	dsn := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// One writer avoids SQLITE_BUSY under WAL; reads are cheap anyway.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema + schemaExtra + schemaRF); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: schema: %w", err)
	}
	// Additive migrations for databases created by earlier versions.
	for _, m := range []string{
		`ALTER TABLE devices ADD COLUMN cfghash TEXT NOT NULL DEFAULT ''`,
	} {
		if _, err := db.Exec(m); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			db.Close()
			return nil, fmt.Errorf("store: migrate: %w", err)
		}
	}
	st := &Store{DB: db}
	if path != ":memory:" && !strings.HasPrefix(path, "file::memory:") {
		ro, err := openRO(path)
		if err != nil {
			db.Close()
			return nil, fmt.Errorf("store: read-only pool: %w", err)
		}
		st.RO = ro
	}
	return st, nil
}

func (s *Store) Close() error {
	if s.RO != nil {
		s.RO.Close()
	}
	return s.DB.Close()
}

// Doc is a UniFi-style JSON document.
type Doc map[string]any

func (d Doc) String(k string) string {
	if v, ok := d[k].(string); ok {
		return v
	}
	return ""
}

func (d Doc) Bool(k string, def bool) bool {
	if v, ok := d[k].(bool); ok {
		return v
	}
	return def
}

func (d Doc) Int(k string, def int) int {
	switch v := d[k].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case int64:
		return int(v)
	case json.Number:
		n, err := v.Int64()
		if err == nil {
			return int(n)
		}
	case string:
		var n int
		if _, err := fmt.Sscanf(v, "%d", &n); err == nil {
			return n
		}
	}
	return def
}

func (d Doc) Strings(k string) []string {
	var out []string
	if l, ok := d[k].([]any); ok {
		for _, x := range l {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
	}
	return out
}

func (d Doc) Docs(k string) []Doc {
	var out []Doc
	if l, ok := d[k].([]any); ok {
		for _, x := range l {
			if m, ok := x.(map[string]any); ok {
				out = append(out, Doc(m))
			}
		}
	}
	return out
}

func decodeDoc(s string) (Doc, error) {
	var d Doc
	if s == "" {
		return Doc{}, nil
	}
	if err := json.Unmarshal([]byte(s), &d); err != nil {
		return nil, err
	}
	return d, nil
}

func encodeDoc(d Doc) string {
	if d == nil {
		return "{}"
	}
	b, _ := json.Marshal(d)
	return string(b)
}

// ---- settings ----

func (s *Store) Setting(ctx context.Context, key string) (Doc, error) {
	var raw string
	err := s.DB.QueryRowContext(ctx, `SELECT doc FROM settings WHERE key=?`, key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return Doc{}, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeDoc(raw)
}

func (s *Store) PutSetting(ctx context.Context, key string, d Doc) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO settings(key, doc) VALUES(?,?)
		ON CONFLICT(key) DO UPDATE SET doc=excluded.doc`, key, encodeDoc(d))
	return err
}

// ---- devices ----

type Device struct {
	MAC                string
	Name               string
	Model              string
	AuthKey            string
	Adopted            bool
	Mode               string
	Doc                Doc
	CfgVersion         string
	LastInform         string
	LastSeen           int64
	IP                 string
	Version            string
	ReportedCfgVersion string
	CfgHash            string
}

const (
	ModeProxy   = "proxy"
	ModeObserve = "observe"
	ModeManaged = "managed"
)

const deviceCols = `mac, name, model, authkey, adopted, mode, doc, cfgversion, last_inform, last_seen, ip, version, reported_cfgversion, cfghash`

func scanDevice(sc interface{ Scan(...any) error }) (*Device, error) {
	var d Device
	var adopted int
	var doc string
	if err := sc.Scan(&d.MAC, &d.Name, &d.Model, &d.AuthKey, &adopted, &d.Mode, &doc, &d.CfgVersion,
		&d.LastInform, &d.LastSeen, &d.IP, &d.Version, &d.ReportedCfgVersion, &d.CfgHash); err != nil {
		return nil, err
	}
	d.Adopted = adopted != 0
	var err error
	if d.Doc, err = decodeDoc(doc); err != nil {
		return nil, err
	}
	return &d, nil
}

// Device returns nil, nil when the MAC is unknown.
func (s *Store) Device(ctx context.Context, mac string) (*Device, error) {
	d, err := scanDevice(s.DB.QueryRowContext(ctx, `SELECT `+deviceCols+` FROM devices WHERE mac=?`, strings.ToLower(mac)))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return d, err
}

func (s *Store) Devices(ctx context.Context) ([]*Device, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+deviceCols+` FROM devices ORDER BY name, mac`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Device
	for rows.Next() {
		d, err := scanDevice(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) PutDevice(ctx context.Context, d *Device) error {
	adopted := 0
	if d.Adopted {
		adopted = 1
	}
	if d.Mode == "" {
		d.Mode = ModeProxy
	}
	_, err := s.DB.ExecContext(ctx, `INSERT INTO devices(`+deviceCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(mac) DO UPDATE SET name=excluded.name, model=excluded.model, authkey=excluded.authkey,
		adopted=excluded.adopted, mode=excluded.mode, doc=excluded.doc, cfgversion=excluded.cfgversion,
		last_inform=excluded.last_inform, last_seen=excluded.last_seen, ip=excluded.ip,
		version=excluded.version, reported_cfgversion=excluded.reported_cfgversion, cfghash=excluded.cfghash`,
		strings.ToLower(d.MAC), d.Name, d.Model, d.AuthKey, adopted, d.Mode, encodeDoc(d.Doc), d.CfgVersion,
		d.LastInform, d.LastSeen, d.IP, d.Version, d.ReportedCfgVersion, d.CfgHash)
	return err
}

// RecordInform updates the volatile per-inform fields without touching config.
func (s *Store) RecordInform(ctx context.Context, mac, ip, version, cfgversion string, full []byte, at time.Time) error {
	if full != nil {
		_, err := s.DB.ExecContext(ctx, `UPDATE devices SET ip=?, version=?, reported_cfgversion=?, last_seen=?, last_inform=? WHERE mac=?`,
			ip, version, cfgversion, at.Unix(), string(full), strings.ToLower(mac))
		return err
	}
	_, err := s.DB.ExecContext(ctx, `UPDATE devices SET ip=?, version=?, reported_cfgversion=?, last_seen=? WHERE mac=?`,
		ip, version, cfgversion, at.Unix(), strings.ToLower(mac))
	return err
}

func (s *Store) SetDeviceMode(ctx context.Context, mac, mode string) error {
	switch mode {
	case ModeProxy, ModeObserve, ModeManaged:
	default:
		return fmt.Errorf("unknown mode %q", mode)
	}
	_, err := s.DB.ExecContext(ctx, `UPDATE devices SET mode=? WHERE mac=?`, mode, strings.ToLower(mac))
	return err
}

// SetDeviceCfgVersion records a new cfgversion and the hash of the config
// content it stands for.
func (s *Store) SetDeviceCfgVersion(ctx context.Context, mac, v, hash string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE devices SET cfgversion=?, cfghash=? WHERE mac=?`, v, hash, strings.ToLower(mac))
	return err
}

// ---- wlans / networks ----

type Object struct {
	ID   string
	Name string
	Doc  Doc
}

func (s *Store) objects(ctx context.Context, table string) ([]Object, error) {
	// Creation (rowid) order: the config generator deploys WLANs in the
	// order the old controller created them (docs/system-cfg.md §9).
	rows, err := s.DB.QueryContext(ctx, `SELECT id, name, doc FROM `+table+` ORDER BY rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Object
	for rows.Next() {
		var o Object
		var doc string
		if err := rows.Scan(&o.ID, &o.Name, &doc); err != nil {
			return nil, err
		}
		if o.Doc, err = decodeDoc(doc); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

func (s *Store) putObject(ctx context.Context, table string, o Object) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO `+table+`(id, name, doc) VALUES(?,?,?)
		ON CONFLICT(id) DO UPDATE SET name=excluded.name, doc=excluded.doc`, o.ID, o.Name, encodeDoc(o.Doc))
	return err
}

func (s *Store) WLANs(ctx context.Context) ([]Object, error)    { return s.objects(ctx, "wlans") }
func (s *Store) Networks(ctx context.Context) ([]Object, error) { return s.objects(ctx, "networks") }
func (s *Store) PutWLAN(ctx context.Context, o Object) error    { return s.putObject(ctx, "wlans", o) }
func (s *Store) PutNetwork(ctx context.Context, o Object) error {
	return s.putObject(ctx, "networks", o)
}

// ---- clients ----

type Client struct {
	MAC        string
	Name       string
	Hostname   string
	Note       string
	FixedAPMAC string
	Blocked    bool
	FirstSeen  int64
	LastSeen   int64
	LastIP     string
	LastAPMAC  string
	LastESSID  string
	LastRadio  string
}

const clientCols = `mac, name, hostname, note, fixed_ap_mac, blocked, first_seen, last_seen, last_ip, last_ap_mac, last_essid, last_radio`

func scanClient(sc interface{ Scan(...any) error }) (*Client, error) {
	var c Client
	var blocked int
	err := sc.Scan(&c.MAC, &c.Name, &c.Hostname, &c.Note, &c.FixedAPMAC, &blocked, &c.FirstSeen, &c.LastSeen,
		&c.LastIP, &c.LastAPMAC, &c.LastESSID, &c.LastRadio)
	c.Blocked = blocked != 0
	return &c, err
}

func (s *Store) Clients(ctx context.Context) ([]*Client, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+clientCols+` FROM clients ORDER BY last_seen DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Client
	for rows.Next() {
		c, err := scanClient(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) Client(ctx context.Context, mac string) (*Client, error) {
	c, err := scanClient(s.DB.QueryRowContext(ctx, `SELECT `+clientCols+` FROM clients WHERE mac=?`, strings.ToLower(mac)))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return c, err
}

// PutClient writes every column (used by import and the UI).
func (s *Store) PutClient(ctx context.Context, c *Client) error {
	blocked := 0
	if c.Blocked {
		blocked = 1
	}
	_, err := s.DB.ExecContext(ctx, `INSERT INTO clients(`+clientCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(mac) DO UPDATE SET name=excluded.name, hostname=excluded.hostname, note=excluded.note,
		fixed_ap_mac=excluded.fixed_ap_mac, blocked=excluded.blocked, first_seen=excluded.first_seen,
		last_seen=excluded.last_seen, last_ip=excluded.last_ip, last_ap_mac=excluded.last_ap_mac,
		last_essid=excluded.last_essid, last_radio=excluded.last_radio`,
		strings.ToLower(c.MAC), c.Name, c.Hostname, c.Note, strings.ToLower(c.FixedAPMAC), blocked, c.FirstSeen,
		c.LastSeen, c.LastIP, strings.ToLower(c.LastAPMAC), c.LastESSID, c.LastRadio)
	return err
}

// SeenClient upserts the volatile fields from a station table entry.
func (s *Store) SeenClient(ctx context.Context, mac, hostname, ip, apMAC, essid, radio string, at int64) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO clients(mac, hostname, first_seen, last_seen, last_ip, last_ap_mac, last_essid, last_radio)
		VALUES(?,?,?,?,?,?,?,?)
		ON CONFLICT(mac) DO UPDATE SET
			hostname=CASE WHEN excluded.hostname<>'' THEN excluded.hostname ELSE clients.hostname END,
			last_seen=excluded.last_seen,
			last_ip=CASE WHEN excluded.last_ip<>'' THEN excluded.last_ip ELSE clients.last_ip END,
			last_ap_mac=excluded.last_ap_mac, last_essid=excluded.last_essid, last_radio=excluded.last_radio`,
		strings.ToLower(mac), hostname, at, at, ip, strings.ToLower(apMAC), essid, radio)
	return err
}

// ---- events ----

type Event struct {
	ID        int64
	TS        int64 // unix ms
	APMAC     string
	ClientMAC string
	Type      string
	VAP       string
	ESSID     string
	Detail    Doc
}

func (s *Store) AddEvent(ctx context.Context, e *Event) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO events(ts, ap_mac, client_mac, type, vap, essid, detail) VALUES(?,?,?,?,?,?,?)`,
		e.TS, strings.ToLower(e.APMAC), strings.ToLower(e.ClientMAC), e.Type, e.VAP, e.ESSID, encodeDoc(e.Detail))
	return err
}

// Events returns events newest first. clientMAC "" means all clients.
func (s *Store) Events(ctx context.Context, clientMAC string, since int64, limit int) ([]*Event, error) {
	q := `SELECT id, ts, ap_mac, client_mac, type, vap, essid, detail FROM events WHERE ts>=?`
	args := []any{since}
	if clientMAC != "" {
		q += ` AND client_mac=?`
		args = append(args, strings.ToLower(clientMAC))
	}
	q += ` ORDER BY ts DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Event
	for rows.Next() {
		var e Event
		var detail string
		if err := rows.Scan(&e.ID, &e.TS, &e.APMAC, &e.ClientMAC, &e.Type, &e.VAP, &e.ESSID, &detail); err != nil {
			return nil, err
		}
		e.Detail, _ = decodeDoc(detail)
		out = append(out, &e)
	}
	return out, rows.Err()
}

// ---- samples ----

type ClientSample struct {
	TS             int64  `json:"ts"`
	ClientMAC      string `json:"client_mac"`
	APMAC          string `json:"ap_mac"`
	Radio          string `json:"radio"`
	ESSID          string `json:"essid"`
	Signal         int    `json:"signal"`
	Noise          int    `json:"noise"`
	TxRate         int    `json:"tx_rate_kbps"`
	RxRate         int    `json:"rx_rate_kbps"`
	TxBytes        int64  `json:"tx_bytes"`
	RxBytes        int64  `json:"rx_bytes"`
	TxPackets      int64  `json:"tx_packets"`
	TxRetries      int64  `json:"tx_retries"`
	WifiTxAttempts int64  `json:"wifi_tx_attempts"`
	WifiTxDropped  int64  `json:"wifi_tx_dropped"`
	APSatisfaction int    `json:"ap_satisfaction"`
	Score          int    `json:"score"`
}

func (s *Store) AddClientSample(ctx context.Context, c *ClientSample) error {
	_, err := s.DB.ExecContext(ctx, `INSERT OR REPLACE INTO client_samples
		(ts, client_mac, ap_mac, radio, essid, signal, noise, tx_rate, rx_rate, tx_bytes, rx_bytes, tx_packets, tx_retries,
		 wifi_tx_attempts, wifi_tx_dropped, ap_satisfaction, score) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		c.TS, strings.ToLower(c.ClientMAC), strings.ToLower(c.APMAC), c.Radio, c.ESSID, c.Signal, c.Noise, c.TxRate, c.RxRate,
		c.TxBytes, c.RxBytes, c.TxPackets, c.TxRetries, c.WifiTxAttempts, c.WifiTxDropped, c.APSatisfaction, c.Score)
	return err
}

func (s *Store) ClientSamples(ctx context.Context, mac string, since int64) ([]*ClientSample, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT ts, client_mac, ap_mac, radio, essid, signal, noise, tx_rate, rx_rate,
		tx_bytes, rx_bytes, tx_packets, tx_retries, wifi_tx_attempts, wifi_tx_dropped, ap_satisfaction, score
		FROM client_samples WHERE client_mac=? AND ts>=? ORDER BY ts`, strings.ToLower(mac), since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*ClientSample
	for rows.Next() {
		var c ClientSample
		if err := rows.Scan(&c.TS, &c.ClientMAC, &c.APMAC, &c.Radio, &c.ESSID, &c.Signal, &c.Noise, &c.TxRate, &c.RxRate,
			&c.TxBytes, &c.RxBytes, &c.TxPackets, &c.TxRetries, &c.WifiTxAttempts, &c.WifiTxDropped, &c.APSatisfaction, &c.Score); err != nil {
			return nil, err
		}
		out = append(out, &c)
	}
	return out, rows.Err()
}

type RadioSample struct {
	TS        int64  `json:"ts"`
	APMAC     string `json:"ap_mac"`
	Radio     string `json:"radio"`
	Channel   int    `json:"channel"`
	BW        int    `json:"bw"`
	TxPower   int    `json:"tx_power"`
	NumSta    int    `json:"num_sta"`
	CUTotal   int    `json:"cu_total"`
	CUSelfTx  int    `json:"cu_self_tx"`
	CUSelfRx  int    `json:"cu_self_rx"`
	CUInterf  int    `json:"cu_interf"`
	Noise     int    `json:"noise"`
	TxPackets int64  `json:"tx_packets"`
	TxRetries int64  `json:"tx_retries"`
}

func (s *Store) AddRadioSample(ctx context.Context, r *RadioSample) error {
	_, err := s.DB.ExecContext(ctx, `INSERT OR REPLACE INTO radio_samples
		(ts, ap_mac, radio, channel, bw, tx_power, num_sta, cu_total, cu_self_tx, cu_self_rx, cu_interf, noise, tx_packets, tx_retries)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		r.TS, strings.ToLower(r.APMAC), r.Radio, r.Channel, r.BW, r.TxPower, r.NumSta, r.CUTotal, r.CUSelfTx, r.CUSelfRx,
		r.CUInterf, r.Noise, r.TxPackets, r.TxRetries)
	return err
}

func (s *Store) RadioSamples(ctx context.Context, apMAC string, since int64) ([]*RadioSample, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT ts, ap_mac, radio, channel, bw, tx_power, num_sta, cu_total, cu_self_tx,
		cu_self_rx, cu_interf, noise, tx_packets, tx_retries FROM radio_samples WHERE ap_mac=? AND ts>=? ORDER BY ts`,
		strings.ToLower(apMAC), since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*RadioSample
	for rows.Next() {
		var r RadioSample
		if err := rows.Scan(&r.TS, &r.APMAC, &r.Radio, &r.Channel, &r.BW, &r.TxPower, &r.NumSta, &r.CUTotal, &r.CUSelfTx,
			&r.CUSelfRx, &r.CUInterf, &r.Noise, &r.TxPackets, &r.TxRetries); err != nil {
			return nil, err
		}
		out = append(out, &r)
	}
	return out, rows.Err()
}

type APSample struct {
	TS         int64   `json:"ts"`
	APMAC      string  `json:"ap_mac"`
	CPU        float64 `json:"cpu"`
	Mem        float64 `json:"mem"`
	Uptime     int64   `json:"uptime"`
	NumSta     int     `json:"num_sta"`
	EthRxBytes int64   `json:"eth_rx_bytes"`
	EthTxBytes int64   `json:"eth_tx_bytes"`
	TempMax    int     `json:"temp_max"`
	Score      int     `json:"score"`
}

func (s *Store) AddAPSample(ctx context.Context, a *APSample) error {
	_, err := s.DB.ExecContext(ctx, `INSERT OR REPLACE INTO ap_samples
		(ts, ap_mac, cpu, mem, uptime, num_sta, eth_rx_bytes, eth_tx_bytes, temp_max, score) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		a.TS, strings.ToLower(a.APMAC), a.CPU, a.Mem, a.Uptime, a.NumSta, a.EthRxBytes, a.EthTxBytes, a.TempMax, a.Score)
	return err
}

func (s *Store) APSamples(ctx context.Context, apMAC string, since int64) ([]*APSample, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT ts, ap_mac, cpu, mem, uptime, num_sta, eth_rx_bytes, eth_tx_bytes, temp_max, score
		FROM ap_samples WHERE ap_mac=? AND ts>=? ORDER BY ts`, strings.ToLower(apMAC), since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*APSample
	for rows.Next() {
		var a APSample
		if err := rows.Scan(&a.TS, &a.APMAC, &a.CPU, &a.Mem, &a.Uptime, &a.NumSta, &a.EthRxBytes, &a.EthTxBytes, &a.TempMax, &a.Score); err != nil {
			return nil, err
		}
		out = append(out, &a)
	}
	return out, rows.Err()
}

// Prune deletes time series and events older than the retention windows.
func (s *Store) Prune(ctx context.Context, now time.Time, samples, events time.Duration) error {
	cut := now.Add(-samples).Unix()
	for _, t := range []string{"client_samples", "radio_samples", "ap_samples"} {
		if _, err := s.DB.ExecContext(ctx, `DELETE FROM `+t+` WHERE ts<?`, cut); err != nil {
			return err
		}
	}
	_, err := s.DB.ExecContext(ctx, `DELETE FROM events WHERE ts<?`, now.Add(-events).UnixMilli())
	return err
}

func (s *Store) Audit(ctx context.Context, user, action, detail string) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO audit(ts, user, action, detail) VALUES(?,?,?,?)`,
		time.Now().Unix(), user, action, detail)
	return err
}

// AllSettings returns every setting document keyed by its key.
func (s *Store) AllSettings(ctx context.Context) (map[string]Doc, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT key, doc FROM settings`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Doc{}
	for rows.Next() {
		var k, raw string
		if err := rows.Scan(&k, &raw); err != nil {
			return nil, err
		}
		d, err := decodeDoc(raw)
		if err != nil {
			return nil, err
		}
		out[k] = d
	}
	return out, rows.Err()
}
