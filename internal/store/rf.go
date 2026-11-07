package store

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
)

// RF data (2026-11-05): neighbouring networks the APs hear, and per-channel
// spectrum snapshots from RF scans. docs/rf.md.
const schemaRF = `
CREATE TABLE IF NOT EXISTS neighbors (
	ap_mac     TEXT NOT NULL,              -- which of our APs heard it
	bssid      TEXT NOT NULL,
	essid      TEXT NOT NULL DEFAULT '',
	band       TEXT NOT NULL DEFAULT '',   -- ng / na / 6e
	channel    INTEGER NOT NULL DEFAULT 0,
	bw         INTEGER NOT NULL DEFAULT 0,
	signal     INTEGER NOT NULL DEFAULT 0, -- dBm, last heard
	security   TEXT NOT NULL DEFAULT '',
	is_unifi   INTEGER NOT NULL DEFAULT 0,
	own        INTEGER NOT NULL DEFAULT 0, -- one of our own APs' BSSIDs
	source     TEXT NOT NULL DEFAULT '',   -- scan (dedicated scan radio) or radio (a serving radio)
	first_seen INTEGER NOT NULL,
	last_seen  INTEGER NOT NULL,
	PRIMARY KEY (ap_mac, bssid)
) WITHOUT ROWID;

-- "spectrum" (first deploy, 2026-11-05) misread spectrum_table_time as an
-- uptime; it is the table's age. Its few rows are dropped.
-- spectrum_survey (same day) keyed rows without the width; a quick scan
-- at another width adds entries for the same channels. Both are re-derived
-- from the next inform, so they are dropped.
DROP TABLE IF EXISTS spectrum;
DROP TABLE IF EXISTS spectrum_survey;
CREATE TABLE IF NOT EXISTS spectrum_channels (
	ap_mac       TEXT NOT NULL,
	radio        TEXT NOT NULL,            -- ng / na / 6e
	scan_ts      INTEGER NOT NULL,         -- unix seconds of the scan: receive time - spectrum_table_time (its age)
	channel      INTEGER NOT NULL,
	width        INTEGER NOT NULL DEFAULT 0,
	utilization  INTEGER NOT NULL DEFAULT 0,  -- % airtime busy on that channel
	interference INTEGER NOT NULL DEFAULT 0,  -- dBm
	PRIMARY KEY (ap_mac, radio, scan_ts, width, channel)
) WITHOUT ROWID;
`

type Neighbor struct {
	APMAC     string `json:"ap_mac"`
	BSSID     string `json:"bssid"`
	ESSID     string `json:"essid"`
	Band      string `json:"band"`
	Channel   int    `json:"channel"`
	BW        int    `json:"bw"`
	Signal    int    `json:"signal"`
	Security  string `json:"security"`
	IsUniFi   bool   `json:"is_unifi"`
	Own       bool   `json:"own"`
	Source    string `json:"source"`
	FirstSeen int64  `json:"first_seen"`
	LastSeen  int64  `json:"last_seen"`
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (s *Store) PutNeighbors(ctx context.Context, ns []Neighbor) error {
	if len(ns) == 0 {
		return nil
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, n := range ns {
		if _, err := tx.ExecContext(ctx, `INSERT INTO neighbors(ap_mac, bssid, essid, band, channel, bw, signal, security, is_unifi, own, source, first_seen, last_seen)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(ap_mac, bssid) DO UPDATE SET essid=excluded.essid, band=excluded.band, channel=excluded.channel,
			bw=excluded.bw, signal=excluded.signal, security=excluded.security, is_unifi=excluded.is_unifi,
			own=excluded.own, source=excluded.source, last_seen=excluded.last_seen`,
			strings.ToLower(n.APMAC), strings.ToLower(n.BSSID), n.ESSID, n.Band, n.Channel, n.BW, n.Signal, n.Security,
			b2i(n.IsUniFi), b2i(n.Own), n.Source, n.LastSeen, n.LastSeen); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) Neighbors(ctx context.Context, since int64) ([]*Neighbor, error) {
	rows, err := s.Reader().QueryContext(ctx, `SELECT ap_mac, bssid, essid, band, channel, bw, signal, security, is_unifi, own, source, first_seen, last_seen
		FROM neighbors WHERE last_seen >= ? ORDER BY signal DESC`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Neighbor
	for rows.Next() {
		var n Neighbor
		var u, o int
		if err := rows.Scan(&n.APMAC, &n.BSSID, &n.ESSID, &n.Band, &n.Channel, &n.BW, &n.Signal, &n.Security, &u, &o, &n.Source, &n.FirstSeen, &n.LastSeen); err != nil {
			return nil, err
		}
		n.IsUniFi, n.Own = u != 0, o != 0
		out = append(out, &n)
	}
	return out, rows.Err()
}

type SpectrumPoint struct {
	Channel      int `json:"channel"`
	Width        int `json:"width"`
	Utilization  int `json:"utilization"`
	Interference int `json:"interference"`
}

type SpectrumScan struct {
	APMAC  string          `json:"ap_mac"`
	Radio  string          `json:"radio"`
	ScanTS int64           `json:"scan_ts"`
	Points []SpectrumPoint `json:"channels"`
}

// LastSpectrumTS is the time of the newest stored scan for a radio (0 if
// none). Every inform repeats the last table, so callers store a scan only
// when its time differs from this by more than the inform jitter.
func (s *Store) LastSpectrumTS(ctx context.Context, apMAC, radio string) int64 {
	var t int64
	s.DB.QueryRowContext(ctx, `SELECT COALESCE(MAX(scan_ts),0) FROM spectrum_channels WHERE ap_mac=? AND radio=?`,
		strings.ToLower(apMAC), radio).Scan(&t)
	return t
}

func (s *Store) PutSpectrum(ctx context.Context, sc SpectrumScan) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, p := range sc.Points {
		if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO spectrum_channels(ap_mac, radio, scan_ts, channel, width, utilization, interference)
			VALUES(?,?,?,?,?,?,?)`, strings.ToLower(sc.APMAC), sc.Radio, sc.ScanTS, p.Channel, p.Width, p.Utilization, p.Interference); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// SpectrumScans returns scans since a time, newest first, grouped per
// (AP, radio, scan).
func (s *Store) SpectrumScans(ctx context.Context, since int64) ([]*SpectrumScan, error) {
	rows, err := s.Reader().QueryContext(ctx, `SELECT ap_mac, radio, scan_ts, channel, width, utilization, interference
		FROM spectrum_channels WHERE scan_ts >= ? ORDER BY scan_ts DESC, ap_mac, radio, width, channel`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*SpectrumScan
	idx := map[string]*SpectrumScan{}
	for rows.Next() {
		var sc SpectrumScan
		var p SpectrumPoint
		if err := rows.Scan(&sc.APMAC, &sc.Radio, &sc.ScanTS, &p.Channel, &p.Width, &p.Utilization, &p.Interference); err != nil {
			return nil, err
		}
		k := fmt.Sprint(sc.APMAC, "|", sc.Radio, "|", sc.ScanTS)
		cur := idx[k]
		if cur == nil {
			cur = &sc
			idx[k] = cur
			out = append(out, cur)
		}
		cur.Points = append(cur.Points, p)
	}
	return out, rows.Err()
}

// PruneRF drops neighbours not heard for a while and old scans.
func (s *Store) PruneRF(ctx context.Context, now time.Time, neighbors, scans time.Duration) error {
	if _, err := s.DB.ExecContext(ctx, `DELETE FROM neighbors WHERE last_seen < ?`, now.Add(-neighbors).Unix()); err != nil {
		return err
	}
	_, err := s.DB.ExecContext(ctx, `DELETE FROM spectrum_channels WHERE scan_ts < ?`, now.Add(-scans).Unix())
	return err
}

// RadioUsage is airtime use of one radio's operating channel over a period.
type RadioUsage struct {
	APMAC, Radio      string
	Samples           int
	AvgBusy, P95Busy  float64 // cu_total %
	AvgOurs, AvgOther float64 // cu_self_tx+rx, cu_interf (total ≈ ours + other)
	MaxBusy           int
	Hourly            [24]float64 // average busy by local hour of day (-1: no data)
	Series            []float64   // hourly averages over the period, oldest first
	Channels          map[int]int // operating channel -> samples (channel changes)
}

// RadioUsageStats aggregates radio_samples since a time. loc is the
// timezone for the hour-of-day profile.
func (s *Store) RadioUsageStats(ctx context.Context, since int64, loc *time.Location) ([]*RadioUsage, error) {
	rows, err := s.Reader().QueryContext(ctx, `SELECT ap_mac, radio, ts, cu_total, cu_self_tx, cu_self_rx, cu_interf, channel
		FROM radio_samples WHERE ts >= ? ORDER BY ap_mac, radio, ts`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type acc struct {
		u              *RadioUsage
		busy           []int
		hourSum        [24]float64
		hourN          [24]int
		bucket         int64
		bSum           float64
		bN             int
		sumO, sumOther float64
	}
	var order []string
	m := map[string]*acc{}
	for rows.Next() {
		var ap, radio string
		var ts int64
		var tot, stx, srx, intf, ch int
		if err := rows.Scan(&ap, &radio, &ts, &tot, &stx, &srx, &intf, &ch); err != nil {
			return nil, err
		}
		k := ap + "|" + radio
		a := m[k]
		if a == nil {
			a = &acc{u: &RadioUsage{APMAC: ap, Radio: radio, Channels: map[int]int{}}, bucket: -1}
			m[k] = a
			order = append(order, k)
		}
		a.busy = append(a.busy, tot)
		a.sumO += float64(stx + srx)
		a.sumOther += float64(intf)
		h := time.Unix(ts, 0).In(loc).Hour()
		a.hourSum[h] += float64(tot)
		a.hourN[h]++
		a.u.Channels[ch]++
		if tot > a.u.MaxBusy {
			a.u.MaxBusy = tot
		}
		b := ts / 3600
		if b != a.bucket {
			if a.bN > 0 {
				a.u.Series = append(a.u.Series, a.bSum/float64(a.bN))
			}
			a.bucket, a.bSum, a.bN = b, 0, 0
		}
		a.bSum += float64(tot)
		a.bN++
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []*RadioUsage
	for _, k := range order {
		a := m[k]
		if a.bN > 0 {
			a.u.Series = append(a.u.Series, a.bSum/float64(a.bN))
		}
		n := len(a.busy)
		a.u.Samples = n
		sum := 0
		for _, b := range a.busy {
			sum += b
		}
		a.u.AvgBusy = float64(sum) / float64(n)
		a.u.AvgOurs, a.u.AvgOther = a.sumO/float64(n), a.sumOther/float64(n)
		sorted := append([]int(nil), a.busy...)
		sort.Ints(sorted)
		a.u.P95Busy = float64(sorted[min(n-1, n*95/100)])
		for h := range a.u.Hourly {
			a.u.Hourly[h] = -1
			if a.hourN[h] > 0 {
				a.u.Hourly[h] = a.hourSum[h] / float64(a.hourN[h])
			}
		}
		out = append(out, a.u)
	}
	return out, nil
}
