package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// Tables added 2026-11-05 (second round): per-user UI state, API keys and
// the MikroTik DHCP lease mirror.
const schemaExtra = `
-- Covers the per-type counts and type filters over long event ranges.
CREATE INDEX IF NOT EXISTS events_ts_type ON events(ts, type);

CREATE TABLE IF NOT EXISTS ui_prefs (
	user  TEXT NOT NULL,             -- Remote-User
	page  TEXT NOT NULL,             -- clients, events, logs
	doc   TEXT NOT NULL,             -- JSON TableState
	PRIMARY KEY (user, page)
);

CREATE TABLE IF NOT EXISTS api_keys (
	id         INTEGER PRIMARY KEY,
	name       TEXT NOT NULL,
	prefix     TEXT NOT NULL,        -- first characters, shown in the UI to tell keys apart
	hash       TEXT NOT NULL UNIQUE, -- sha256 of the whole key; the key itself is never stored
	scope      TEXT NOT NULL DEFAULT 'read',
	created_at INTEGER NOT NULL,
	created_by TEXT NOT NULL,
	last_used  INTEGER NOT NULL DEFAULT 0,
	revoked_at INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS router_leases (
	mac        TEXT PRIMARY KEY,     -- lower-case colon form
	address    TEXT NOT NULL DEFAULT '',
	host_name  TEXT NOT NULL DEFAULT '',
	comment    TEXT NOT NULL DEFAULT '',
	status     TEXT NOT NULL DEFAULT '',
	dynamic    INTEGER NOT NULL DEFAULT 0,
	updated    INTEGER NOT NULL DEFAULT 0
);
`

// ---- read-only pool ----

// RO returns the read-only connection pool used for UI tables and the API,
// so long queries (90 days of events) never hold the single writer.
func (s *Store) Reader() *sql.DB {
	if s.RO != nil {
		return s.RO
	}
	return s.DB
}

func openRO(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=busy_timeout(5000)&_pragma=query_only(1)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// ---- UI prefs ----

func (s *Store) Pref(ctx context.Context, user, page string, v any) (bool, error) {
	var raw string
	err := s.DB.QueryRowContext(ctx, `SELECT doc FROM ui_prefs WHERE user=? AND page=?`, user, page).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal([]byte(raw), v)
}

func (s *Store) PutPref(ctx context.Context, user, page string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = s.DB.ExecContext(ctx, `INSERT INTO ui_prefs(user, page, doc) VALUES(?,?,?)
		ON CONFLICT(user, page) DO UPDATE SET doc=excluded.doc`, user, page, string(b))
	return err
}

func (s *Store) DeletePref(ctx context.Context, user, page string) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM ui_prefs WHERE user=? AND page=?`, user, page)
	return err
}

// ---- API keys ----

type APIKey struct {
	ID        int64
	Name      string
	Prefix    string
	Scope     string
	CreatedAt int64
	CreatedBy string
	LastUsed  int64
	RevokedAt int64
}

const KeyPrefix = "apc_"

func hashKey(k string) string {
	h := sha256.Sum256([]byte(k))
	return hex.EncodeToString(h[:])
}

// CreateAPIKey returns the new key in clear. It is shown once and only its
// hash is stored.
func (s *Store) CreateAPIKey(ctx context.Context, name, user string) (string, error) {
	b := make([]byte, 25)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	key := KeyPrefix + strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b))
	_, err := s.DB.ExecContext(ctx, `INSERT INTO api_keys(name, prefix, hash, scope, created_at, created_by) VALUES(?,?,?,?,?,?)`,
		name, key[:len(KeyPrefix)+6], hashKey(key), "read", time.Now().Unix(), user)
	return key, err
}

func (s *Store) APIKeys(ctx context.Context) ([]*APIKey, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, name, prefix, scope, created_at, created_by, last_used, revoked_at
		FROM api_keys ORDER BY revoked_at<>0, id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*APIKey
	for rows.Next() {
		var k APIKey
		if err := rows.Scan(&k.ID, &k.Name, &k.Prefix, &k.Scope, &k.CreatedAt, &k.CreatedBy, &k.LastUsed, &k.RevokedAt); err != nil {
			return nil, err
		}
		out = append(out, &k)
	}
	return out, rows.Err()
}

func (s *Store) RevokeAPIKey(ctx context.Context, id int64) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE api_keys SET revoked_at=? WHERE id=? AND revoked_at=0`, time.Now().Unix(), id)
	return err
}

// AuthenticateAPIKey returns the live key matching k, or nil.
func (s *Store) AuthenticateAPIKey(ctx context.Context, k string) (*APIKey, error) {
	if !strings.HasPrefix(k, KeyPrefix) {
		return nil, nil
	}
	var key APIKey
	err := s.DB.QueryRowContext(ctx, `SELECT id, name, prefix, scope, created_at, created_by, last_used, revoked_at
		FROM api_keys WHERE hash=? AND revoked_at=0`, hashKey(k)).
		Scan(&key.ID, &key.Name, &key.Prefix, &key.Scope, &key.CreatedAt, &key.CreatedBy, &key.LastUsed, &key.RevokedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if now := time.Now().Unix(); now-key.LastUsed >= 60 {
		s.DB.ExecContext(ctx, `UPDATE api_keys SET last_used=? WHERE id=?`, now, key.ID)
		key.LastUsed = now
	}
	return &key, nil
}

// ---- router leases ----

type RouterLease struct {
	MAC      string `json:"mac"`
	Address  string `json:"address"`
	HostName string `json:"host_name"`
	Comment  string `json:"comment"`
	Status   string `json:"status"`
	Dynamic  bool   `json:"dynamic"`
	Updated  int64  `json:"updated"`
}

// ReplaceRouterLeases swaps in a complete lease table from one sync.
func (s *Store) ReplaceRouterLeases(ctx context.Context, leases []RouterLease) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM router_leases`); err != nil {
		return err
	}
	now := time.Now().Unix()
	for _, l := range leases {
		dyn := 0
		if l.Dynamic {
			dyn = 1
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO router_leases(mac, address, host_name, comment, status, dynamic, updated)
			VALUES(?,?,?,?,?,?,?)`, strings.ToLower(l.MAC), l.Address, l.HostName, l.Comment, l.Status, dyn, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) RouterLeases(ctx context.Context) (map[string]*RouterLease, error) {
	rows, err := s.Reader().QueryContext(ctx, `SELECT mac, address, host_name, comment, status, dynamic, updated FROM router_leases`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]*RouterLease{}
	for rows.Next() {
		var l RouterLease
		var dyn int
		if err := rows.Scan(&l.MAC, &l.Address, &l.HostName, &l.Comment, &l.Status, &dyn, &l.Updated); err != nil {
			return nil, err
		}
		l.Dynamic = dyn != 0
		out[l.MAC] = &l
	}
	return out, rows.Err()
}

// ---- audit ----

type AuditEntry struct {
	ID     int64  `json:"id"`
	TS     int64  `json:"ts"`
	User   string `json:"user"`
	Action string `json:"action"`
	Detail string `json:"detail"`
}

func (s *Store) AuditLog(ctx context.Context, limit int) ([]*AuditEntry, error) {
	rows, err := s.Reader().QueryContext(ctx, `SELECT id, ts, user, action, detail FROM audit ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*AuditEntry
	for rows.Next() {
		var a AuditEntry
		if err := rows.Scan(&a.ID, &a.TS, &a.User, &a.Action, &a.Detail); err != nil {
			return nil, err
		}
		out = append(out, &a)
	}
	return out, rows.Err()
}
