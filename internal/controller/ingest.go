package controller

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aquarat/ap-coordinator-lite/internal/score"
	"github.com/aquarat/ap-coordinator-lite/internal/store"
)

// sampleEvery is the time-series resolution. Full informs arrive every
// ~12 s; one sample a minute is plenty for a house and keeps SQLite small.
const sampleEvery = 60 * time.Second

type staCounters struct {
	txBytes, rxBytes, txAttempts, txRetries, txDropped int64
	uptime                                             int64
}

type deviceStats struct {
	lastSample time.Time
	sta        map[string]staCounters
	// Latest computed scores, for the UI.
	clientScores map[string]score.Result
	apScore      int
}

// recentEvents keeps per-client failure timestamps for the scoring window.
type recentEvents struct {
	mu     sync.Mutex
	window time.Duration
	by     map[string][]recentEvent
}

type recentEvent struct {
	at  time.Time
	typ string
}

func newRecentEvents(window time.Duration) *recentEvents {
	return &recentEvents{window: window, by: map[string][]recentEvent{}}
}

func (r *recentEvents) add(mac, typ string, at time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.by[mac] = append(r.prune(mac, at), recentEvent{at, typ})
}

func (r *recentEvents) prune(mac string, now time.Time) []recentEvent {
	l := r.by[mac]
	i := 0
	for i < len(l) && now.Sub(l[i].at) > r.window {
		i++
	}
	return l[i:]
}

func (r *recentEvents) counts(mac string, now time.Time) (auth, dns, dhcp int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	l := r.prune(mac, now)
	r.by[mac] = l
	for _, e := range l {
		switch e.typ {
		case "failure":
			auth++
		case "dns timeout":
			dns++
		case "dhcp timeout", "dhcp failure":
			dhcp++
		}
	}
	return
}

func (c *Controller) ingest(ctx context.Context, dev *store.Device, inf *Inform, raw []byte, now time.Time) {
	if inf.InformAsNotif {
		c.ingestNotif(ctx, dev, inf, now)
		c.st.RecordInform(ctx, dev.MAC, inf.IP, inf.Version, inf.CfgVersion, nil, now)
		return
	}
	if err := c.st.RecordInform(ctx, dev.MAC, inf.IP, inf.Version, inf.CfgVersion, raw, now); err != nil {
		c.log.Warn("record inform", "err", err)
	}
	if !inf.IsFull() {
		return
	}

	c.mu.Lock()
	ds := c.stats[dev.MAC]
	if ds == nil {
		ds = &deviceStats{sta: map[string]staCounters{}, clientScores: map[string]score.Result{}, apScore: -1}
		c.stats[dev.MAC] = ds
	}
	due := now.Sub(ds.lastSample) >= sampleEvery-5*time.Second
	var interval float64
	if !ds.lastSample.IsZero() {
		interval = now.Sub(ds.lastSample).Seconds()
	}
	if due {
		ds.lastSample = now
	}
	c.mu.Unlock()

	// Clients are always refreshed (cheap upsert); samples only when due.
	radios := map[string]Radio{}
	for _, r := range inf.RadioTable {
		radios[r.Name] = r
	}
	ts := now.Truncate(time.Minute).Unix()
	var scores []int
	var bytes []int64
	newCounters := map[string]staCounters{}
	numSta := 0
	type radioAgg struct {
		ch, bw, txp, sta int
		txPkts, txRetr   int64
	}
	ragg := map[string]*radioAgg{}

	for _, v := range inf.VapTable {
		if v.Usage != "user" && v.Usage != "" {
			continue
		}
		if v.Radio == "scan" {
			continue
		}
		ra := ragg[v.RadioName]
		if ra == nil {
			ra = &radioAgg{ch: v.Channel, bw: v.BW, txp: v.TxPower}
			ragg[v.RadioName] = ra
		}
		ra.sta += v.NumSta
		ra.txPkts += v.TxPackets
		ra.txRetr += v.TxRetries
		numSta += v.NumSta
		rad := radios[v.RadioName]
		for _, s := range v.StaTable {
			mac := strings.ToLower(s.MAC)
			c.st.SeenClient(ctx, mac, s.Hostname, s.IP, dev.MAC, v.ESSID, v.Radio, now.Unix())
			cur := staCounters{s.TxBytes, s.RxBytes, s.WifiTxAttempts, s.TxRetries, s.WifiTxDropped, s.Uptime}
			newCounters[mac] = cur
			if !due {
				continue
			}
			in := score.ClientInput{
				Band: v.Radio, Signal: s.Signal, Noise: s.Noise, TxRateKb: s.TxRate, RxRateKb: s.RxRate,
				IntervalSec: interval, TxBytes: -1, RxBytes: -1, TxAttempts: -1, TxRetries: -1, TxDropped: -1,
				ChannelBusy: rad.AthStats.CUTotal, ChannelInterf: rad.AthStats.CUInterf,
			}
			if prev, ok := ds.sta[mac]; ok && interval > 0 && cur.uptime >= prev.uptime {
				in.TxBytes = nonNeg(cur.txBytes - prev.txBytes)
				in.RxBytes = nonNeg(cur.rxBytes - prev.rxBytes)
				in.TxAttempts = nonNeg(cur.txAttempts - prev.txAttempts)
				in.TxRetries = nonNeg(cur.txRetries - prev.txRetries)
				in.TxDropped = nonNeg(cur.txDropped - prev.txDropped)
			}
			in.AuthFailures, in.DNSTimeouts, in.DHCPFailures = c.recent.counts(mac, now)
			res := score.Client(in)
			c.mu.Lock()
			ds.clientScores[mac] = res
			c.mu.Unlock()
			scores = append(scores, res.Score)
			bytes = append(bytes, max(in.TxBytes, 0)+max(in.RxBytes, 0))
			c.st.AddClientSample(ctx, &store.ClientSample{
				TS: ts, ClientMAC: mac, APMAC: dev.MAC, Radio: v.Radio, ESSID: v.ESSID,
				Signal: s.Signal, Noise: s.Noise, TxRate: s.TxRate, RxRate: s.RxRate,
				TxBytes: s.TxBytes, RxBytes: s.RxBytes, TxPackets: s.TxPackets, TxRetries: s.TxRetries,
				WifiTxAttempts: s.WifiTxAttempts, WifiTxDropped: s.WifiTxDropped,
				APSatisfaction: s.Satisfaction, Score: res.Score,
			})
		}
	}
	c.mu.Lock()
	ds.sta = newCounters
	c.mu.Unlock()
	if !due {
		return
	}

	for name, ra := range ragg {
		rad := radios[name]
		c.st.AddRadioSample(ctx, &store.RadioSample{
			TS: ts, APMAC: dev.MAC, Radio: rad.Radio, Channel: ra.ch, BW: ra.bw, TxPower: ra.txp, NumSta: ra.sta,
			CUTotal: rad.AthStats.CUTotal, CUSelfTx: rad.AthStats.CUSelfTx, CUSelfRx: rad.AthStats.CUSelfRx,
			CUInterf: rad.AthStats.CUInterf, Noise: rad.AthStats.NoiseFloor, TxPackets: ra.txPkts, TxRetries: ra.txRetr,
		})
	}
	apScore := score.Aggregate(scores, bytes)
	c.mu.Lock()
	ds.apScore = apScore
	c.mu.Unlock()
	a := &store.APSample{TS: ts, APMAC: dev.MAC, NumSta: numSta, Score: apScore}
	if inf.SystemStats != nil {
		a.CPU, _ = strconv.ParseFloat(string(inf.SystemStats.CPU), 64)
		a.Mem, _ = strconv.ParseFloat(string(inf.SystemStats.Mem), 64)
	}
	a.Uptime = inf.Uptime
	for _, ifc := range inf.IfTable {
		if ifc.Name == "eth0" {
			a.EthRxBytes, a.EthTxBytes = ifc.RxBytes, ifc.TxBytes
		}
	}
	for _, t := range inf.Temperatures {
		if int(t.Value) > a.TempMax {
			a.TempMax = int(t.Value)
		}
	}
	c.st.AddAPSample(ctx, a)
	c.ingestRF(ctx, dev, inf, now)
}

// ingestRF records the neighbouring networks the AP hears and any new
// per-channel spectrum survey (once per minute, with the other samples).
func (c *Controller) ingestRF(ctx context.Context, dev *store.Device, inf *Inform, now time.Time) {
	own := map[string]bool{} // middle three octets of our APs' MACs; BSSIDs share them
	if devs, err := c.st.Devices(ctx); err == nil {
		for _, d := range devs {
			if len(d.MAC) == 17 {
				own[d.MAC[3:11]] = true
			}
		}
	}
	var ns []store.Neighbor
	add := func(e ScanEntry, src string) {
		b := strings.ToLower(e.BSSID)
		if len(b) != 17 {
			return
		}
		ns = append(ns, store.Neighbor{APMAC: dev.MAC, BSSID: b, ESSID: e.ESSID, Band: e.Band, Channel: e.Channel, BW: e.BW,
			Signal: e.Signal, Security: e.Security, IsUniFi: e.IsUniFi, Own: e.IsUniFi && own[b[3:11]], Source: src,
			LastSeen: now.Unix() - int64(e.Age)})
	}
	for _, r := range inf.RadioTable {
		for _, e := range r.ScanTable {
			add(e, "radio")
		}
	}
	for _, r := range inf.ScanRadioTable {
		for _, e := range r.ScanTable {
			add(e, "scan")
		}
	}
	if err := c.st.PutNeighbors(ctx, ns); err != nil {
		c.log.Warn("neighbors", "mac", dev.MAC, "err", err)
	}
	for _, r := range inf.RadioTable {
		// spectrum_table_time is the table's age in seconds (verified live
		// 2026-11-05: it grows in real time and both APs reported the same
		// value). Every inform repeats the last table, so store it only
		// when the scan time moved by more than the inform jitter.
		if r.SpectrumTableTime <= 0 || len(r.SpectrumTable) == 0 {
			continue
		}
		scanTS := now.Unix() - r.SpectrumTableTime
		if d := scanTS - c.st.LastSpectrumTS(ctx, dev.MAC, r.Radio); d > -300 && d < 300 {
			continue
		}
		sc := store.SpectrumScan{APMAC: dev.MAC, Radio: r.Radio, ScanTS: scanTS}
		for _, e := range r.SpectrumTable {
			sc.Points = append(sc.Points, store.SpectrumPoint{Channel: e.Channel, Width: e.Width, Utilization: e.Utilization, Interference: e.Interference})
		}
		if err := c.st.PutSpectrum(ctx, sc); err != nil {
			c.log.Warn("spectrum", "mac", dev.MAC, "err", err)
		} else {
			c.log.Info("spectrum survey stored", "mac", dev.MAC, "radio", r.Radio, "channels", len(sc.Points), "taken", time.Unix(sc.ScanTS, 0).UTC())
		}
	}
}

func nonNeg(v int64) int64 {
	if v < 0 {
		return -1
	}
	return v
}

func (c *Controller) ingestNotif(ctx context.Context, dev *store.Device, inf *Inform, now time.Time) {
	var n Notif
	if len(inf.NotifPayload) == 0 || json.Unmarshal(inf.NotifPayload, &n) != nil {
		return
	}
	if c.scanEvent(dev, n) { // per-channel quick-scan progress, not a client event
		return
	}
	typ := n.S("event_type")
	if typ == "" {
		typ = inf.NotifReason
	}
	client := strings.ToLower(n.S("mac"))
	ts := now.UnixMilli()
	// auth_utc is the AP's own timestamp for the event, when present.
	if f, err := strconv.ParseFloat(n.S("auth_utc"), 64); err == nil && f > 1e9 && typ == "association" {
		ts = int64(f * 1000)
	}
	essid := ""
	if vap := n.S("vap"); vap != "" {
		essid = c.essidFor(dev, vap)
	}
	if client != "" {
		c.recent.add(client, typ, now)
	}
	if err := c.st.AddEvent(ctx, &store.Event{
		TS: ts, APMAC: dev.MAC, ClientMAC: client, Type: typ, VAP: n.S("vap"), ESSID: essid, Detail: store.Doc(n),
	}); err != nil {
		c.log.Warn("add event", "err", err)
	}
}

// essidFor maps a VAP interface name to its SSID using the AP's last full
// inform.
func (c *Controller) essidFor(dev *store.Device, vap string) string {
	d, err := c.st.Device(context.Background(), dev.MAC)
	if err != nil || d == nil || d.LastInform == "" {
		return ""
	}
	var inf struct {
		VapTable []struct {
			Name  string `json:"name"`
			ESSID string `json:"essid"`
		} `json:"vap_table"`
	}
	if json.Unmarshal([]byte(d.LastInform), &inf) != nil {
		return ""
	}
	for _, v := range inf.VapTable {
		if v.Name == vap {
			return v.ESSID
		}
	}
	return ""
}

// ClientScore returns the latest score for a client on any AP.
func (c *Controller) ClientScore(mac string) (score.Result, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, ds := range c.stats {
		if r, ok := ds.clientScores[strings.ToLower(mac)]; ok {
			return r, true
		}
	}
	return score.Result{}, false
}

// APScore returns the latest aggregate score for an AP (-1 if none yet).
func (c *Controller) APScore(mac string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	if ds := c.stats[strings.ToLower(mac)]; ds != nil {
		return ds.apScore
	}
	return -1
}
