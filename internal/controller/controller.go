// Package controller is the device side of ap-coordinator-lite: the /inform HTTP
// endpoint the APs talk to.
//
// Each device has a mode (store.Mode*):
//
//   - proxy: the inform is forwarded unchanged to the old UniFi controller
//     and its reply returned byte for byte, so that controller stays
//     authoritative. If it is down (or scaled to zero)
//     we answer noop ourselves, which leaves the AP's config untouched.
//   - observe: we always answer noop. The AP keeps its current config.
//   - managed: we own the config. When the AP's cfgversion differs from the
//     one we generated, we answer setparam with mgmt_cfg + system_cfg.
//
// In every mode the inform is decoded and recorded (stats, events, clients).
package controller

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	mrand "math/rand/v2"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aquarat/ap-coordinator-lite/internal/inform"
	"github.com/aquarat/ap-coordinator-lite/internal/store"
)

// Provision is the generated configuration for one device.
type Provision struct {
	MgmtCfg    string // key=value lines, includes "cfgversion=<CfgVersion>"
	SystemCfg  string
	BlockedSta string // blocked client MACs joined by "\n", "" if none
	CfgVersion string
	// ConfigMeta, when non-nil, is the device's interface-index table with
	// new allocations added. It must be saved when this config is pushed so
	// interface names stay fixed (docs/system-cfg.md §3).
	ConfigMeta map[string]any
}

// ConfigSource renders a device's configuration. Implemented by
// internal/cfggen. Render must be pure: the same inputs and cfgversion give
// byte-identical output. The controller owns cfgversion bookkeeping.
type ConfigSource interface {
	Render(ctx context.Context, dev *store.Device, cfgversion string) (*Provision, error)
}

// ContentHash identifies a rendered config independent of its cfgversion.
func ContentHash(p *Provision) string {
	h := sha256.New()
	for _, line := range strings.Split(p.MgmtCfg, "\n") {
		if !strings.HasPrefix(line, "cfgversion=") {
			h.Write([]byte(line + "\n"))
		}
	}
	h.Write([]byte("\x00" + p.SystemCfg + "\x00" + p.BlockedSta))
	return hex.EncodeToString(h.Sum(nil))
}

// NewCfgVersion returns 16 random lower-case hex characters, the format the
// UniFi controller uses (docs/protocol.md §5.1).
func NewCfgVersion() string {
	b := make([]byte, 8)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// Desired renders dev's config and returns it with the cfgversion the device
// should report: the stored one if the content is unchanged, otherwise a new
// one, which is saved.
func Desired(ctx context.Context, st *store.Store, src ConfigSource, dev *store.Device) (*Provision, error) {
	probe, err := src.Render(ctx, dev, "")
	if err != nil {
		return nil, err
	}
	hash := ContentHash(probe)
	ver := dev.CfgVersion
	if hash != dev.CfgHash || ver == "" {
		ver = NewCfgVersion()
		if err := st.SetDeviceCfgVersion(ctx, dev.MAC, ver, hash); err != nil {
			return nil, err
		}
		dev.CfgVersion, dev.CfgHash = ver, hash
	}
	return src.Render(ctx, dev, ver)
}

type Options struct {
	// Upstream is the old controller's inform URL used in proxy mode, e.g.
	// http://unifi_unifi-network-application:8080/inform. Empty disables
	// proxying (proxy devices are then treated like observe).
	Upstream string
	// Interval is the inform interval (seconds) we ask for in our own noop
	// replies. 0 omits it, leaving the AP's current interval.
	Interval int
	// CaptureDir, if set, receives every setparam the upstream controller
	// sends (they contain the full system_cfg: a free reference sample).
	CaptureDir string
	// AllowManaged must be true for managed-mode devices to be sent config;
	// otherwise they are answered noop. A global safety catch.
	AllowManaged bool
	// AllowAdoption enables the experimental adoption of default-key
	// devices. Untested: no spare device has been available.
	AllowAdoption bool
}

type Controller struct {
	st   *store.Store
	cfg  ConfigSource
	opts Options
	log  *slog.Logger
	hc   *http.Client

	mu                sync.Mutex
	stats             map[string]*deviceStats // per AP MAC: previous counters for deltas
	recent            *recentEvents
	pending           map[string]*Pending     // default-key devices seen (adoption candidates)
	upstreamUp        time.Time               // last successful proxy round trip
	upstreamDownUntil time.Time               // skip the upstream until then after a failure
	connected         map[string]bool         // managed devices greeted since start (§3.2.3)
	reboots           map[string]queuedReboot // memory watchdog reboots awaiting the next stats inform

	// on-demand quick scans (scan.go)
	scanOnce sync.Once
	scanSt   *scanState
}

// upstreamBackoff: after a failed proxy attempt, answer locally for this
// long. While the old controller is scaled to zero, a Docker Swarm VIP
// has no backends and connections hang until the dial timeout; without a
// back-off every inform would pay that delay.
const upstreamBackoff = 30 * time.Second

// Pending is an unadopted device that has informed with the default key.
type Pending struct {
	MAC, IP, Model, Version, InformURL string
	LastSeen                           time.Time
}

func New(st *store.Store, cfg ConfigSource, opts Options, log *slog.Logger) *Controller {
	return &Controller{
		st: st, cfg: cfg, opts: opts, log: log,
		hc: &http.Client{
			Timeout: 8 * time.Second,
			Transport: &http.Transport{
				DialContext:           (&net.Dialer{Timeout: 1500 * time.Millisecond}).DialContext,
				ResponseHeaderTimeout: 6 * time.Second,
				MaxIdleConns:          4,
				IdleConnTimeout:       30 * time.Second,
			},
		},
		stats:     map[string]*deviceStats{},
		recent:    newRecentEvents(15 * time.Minute),
		pending:   map[string]*Pending{},
		connected: map[string]bool{},
	}
}

const maxBody = 4 << 20

// ServeHTTP handles POST /inform.
func (c *Controller) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody))
	if err != nil {
		http.Error(w, "read error", http.StatusBadRequest)
		return
	}
	resp, err := c.handle(r.Context(), r, body)
	if err != nil {
		c.log.Warn("inform", "remote", r.RemoteAddr, "err", err)
		var he httpError
		if errors.As(err, &he) {
			http.Error(w, he.msg, he.code)
		} else {
			http.Error(w, "error", http.StatusInternalServerError)
		}
		return
	}
	w.Header().Set("Content-Type", "application/x-binary")
	w.Write(resp)
}

type httpError struct {
	code int
	msg  string
}

func (e httpError) Error() string { return fmt.Sprintf("%d %s", e.code, e.msg) }

func (c *Controller) handle(ctx context.Context, r *http.Request, body []byte) ([]byte, error) {
	h, err := inform.ParseHeader(body)
	if err != nil {
		return nil, httpError{http.StatusBadRequest, "bad packet"}
	}
	mac := h.MAC.String()
	dev, err := c.st.Device(ctx, mac)
	if err != nil {
		return nil, err
	}
	if dev == nil || dev.AuthKey == "" {
		return c.handleUnknown(ctx, h, r)
	}
	key, err := inform.ParseKey(dev.AuthKey)
	if err != nil {
		return nil, err
	}
	pkt, err := h.Decrypt(key)
	if err != nil {
		// Default key from a known device: either an adoption in progress
		// (experimental) or a device that was factory reset.
		if def, _ := inform.ParseKey(inform.DefaultAuthKey); def != nil {
			if p, derr := h.Decrypt(def); derr == nil {
				if adopting(dev) {
					return c.adoptReply(ctx, dev, p, def)
				}
				c.notePending(p, r)
				return nil, httpError{http.StatusNotFound, "device reset to defaults; re-adopt"}
			}
		}
		return nil, httpError{http.StatusBadRequest, "decrypt failed"}
	}
	if adopting(dev) {
		c.finishAdoption(ctx, dev)
	}
	var inf Inform
	if err := json.Unmarshal(pkt.Payload, &inf); err != nil {
		return nil, fmt.Errorf("payload json: %w", err)
	}
	now := time.Now()
	c.ingest(ctx, dev, &inf, pkt.Payload, now)

	switch dev.Mode {
	case store.ModeProxy:
		c.mu.Lock()
		skip := now.Before(c.upstreamDownUntil)
		c.mu.Unlock()
		if c.opts.Upstream != "" && !skip {
			if resp, err := c.proxy(ctx, r, body, dev, key); err == nil {
				return resp, nil
			} else {
				c.log.Debug("upstream unavailable, answering noop", "mac", mac, "err", err)
				c.mu.Lock()
				c.upstreamDownUntil = time.Now().Add(upstreamBackoff)
				c.mu.Unlock()
			}
		}
		return c.reply(pkt, key, c.noop(ctx, &inf))
	case store.ModeManaged:
		if !c.opts.AllowManaged {
			return c.reply(pkt, key, c.noop(ctx, &inf))
		}
		return c.managed(ctx, dev, &inf, pkt, key)
	default: // observe
		return c.reply(pkt, key, c.noop(ctx, &inf))
	}
}

// reply encrypts msg for the device, mirroring its encryption mode. Replies
// are never compressed (matches the controller: flags 0x9 for GCM devices).
func (c *Controller) reply(req *inform.Packet, key []byte, msg map[string]any) ([]byte, error) {
	b, err := json.Marshal(msg)
	if err != nil {
		return nil, err
	}
	flags := inform.FlagEncrypted | (req.Flags & inform.FlagAESGCM)
	return inform.Encode(&inform.Packet{MAC: req.MAC, Flags: flags, Payload: b}, key)
}

func serverTime() string { return strconv.FormatInt(time.Now().UnixMilli(), 10) }

// noop builds the controller's "nothing to do" reply (docs/protocol.md §3.1):
// a bare noop for event notifications, and for stats informs the interval
// plus the fields the real controller always sends to APs.
func (c *Controller) noop(ctx context.Context, inf *Inform) map[string]any {
	m := map[string]any{"_type": "noop", "server_time_in_utc": serverTime()}
	if inf != nil && inf.InformAsNotif {
		return m
	}
	m["interval"] = c.interval(ctx)
	m["live_update"] = false
	m["include_blocks"] = []string{"multicast", "pathmon"}
	return m
}

// interval follows the controller's rule for small sites: max(N*5 +
// rand[0,5), 10) seconds for N devices, unless overridden.
func (c *Controller) interval(ctx context.Context) int {
	if c.opts.Interval > 0 {
		return c.opts.Interval
	}
	n := 1
	if devs, err := c.st.Devices(ctx); err == nil && len(devs) > 0 {
		n = len(devs)
	}
	return max(n*5+mrand.IntN(5), 10)
}

// proxy forwards the raw inform to the upstream controller and returns its
// raw reply. The reply is also decoded so setparams can be captured.
func (c *Controller) proxy(ctx context.Context, r *http.Request, body []byte, dev *store.Device, key []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.opts.Upstream, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	for _, h := range []string{"User-Agent", "Content-Type", "Accept"} {
		if v := r.Header.Get(h); v != "" {
			req.Header.Set(h, v)
		}
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	rb, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("upstream status %d", resp.StatusCode)
	}
	c.mu.Lock()
	c.upstreamUp = time.Now()
	c.mu.Unlock()
	if p, err := inform.Decode(rb, key); err == nil {
		var m map[string]any
		if json.Unmarshal(p.Payload, &m) == nil {
			t, _ := m["_type"].(string)
			if t != "noop" {
				c.log.Info("upstream sent", "mac", dev.MAC, "type", t)
				c.capture(dev.MAC, t, p.Payload)
			}
		}
	}
	return rb, nil
}

func (c *Controller) capture(mac, typ string, payload []byte) {
	if c.opts.CaptureDir == "" {
		return
	}
	name := fmt.Sprintf("%s-%s-%s.json", time.Now().UTC().Format("20060102T150405.000"), strings.ReplaceAll(mac, ":", ""), typ)
	if err := os.WriteFile(filepath.Join(c.opts.CaptureDir, name), payload, 0o600); err != nil {
		c.log.Warn("capture", "err", err)
	}
}

// UpstreamLastOK is when the upstream controller last answered.
// ManagedAllowed reports whether the managed-mode safety catch is off.
func (c *Controller) ManagedAllowed() bool { return c.opts.AllowManaged }

// HasUpstream reports whether proxy mode has an old controller to forward to.
func (c *Controller) HasUpstream() bool { return c.opts.Upstream != "" }

func (c *Controller) UpstreamLastOK() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.upstreamUp
}

// managed answers a device we own (docs/protocol.md §5.2): a full setparam
// when its cfgversion is stale, the "just connected" setparam on the first
// stats inform after we start, otherwise noop. Notifications never
// provision.
func (c *Controller) managed(ctx context.Context, dev *store.Device, inf *Inform, pkt *inform.Packet, key []byte) ([]byte, error) {
	if c.cfg == nil || inf.InformAsNotif {
		return c.reply(pkt, key, c.noop(ctx, inf))
	}
	p, err := Desired(ctx, c.st, c.cfg, dev)
	if err != nil {
		// Never push something half-generated: keep the AP as it is.
		c.log.Error("config generation failed; answering noop", "mac", dev.MAC, "err", err)
		return c.reply(pkt, key, c.noop(ctx, inf))
	}
	if inf.CfgVersion != p.CfgVersion {
		c.log.Info("provisioning", "mac", dev.MAC, "device_cfgversion", inf.CfgVersion, "want", p.CfgVersion)
		c.st.Audit(ctx, "controller", "provision", dev.MAC+" "+inf.CfgVersion+" -> "+p.CfgVersion)
		c.mu.Lock()
		c.connected[dev.MAC] = true
		c.mu.Unlock()
		if p.ConfigMeta != nil {
			dev.Doc["config_meta"] = p.ConfigMeta
			if err := c.st.PutDevice(ctx, dev); err != nil {
				c.log.Error("saving config_meta; not provisioning", "mac", dev.MAC, "err", err)
				return c.reply(pkt, key, c.noop(ctx, inf))
			}
		}
		if c.opts.CaptureDir != "" {
			b, _ := json.Marshal(p)
			c.capture(dev.MAC, "sent-setparam", b)
		}
		return c.reply(pkt, key, map[string]any{
			"_type":              "setparam",
			"cfgversion":         p.CfgVersion,
			"system_cfg":         p.SystemCfg,
			"blocked_sta":        p.BlockedSta,
			"mgmt_cfg":           p.MgmtCfg,
			"server_time_in_utc": serverTime(),
		})
	}
	c.mu.Lock()
	first := !c.connected[dev.MAC]
	c.connected[dev.MAC] = true
	c.mu.Unlock()
	if first {
		return c.reply(pkt, key, map[string]any{
			"_type":              "setparam",
			"blocked_sta":        p.BlockedSta,
			"interval":           c.interval(ctx),
			"server_time_in_utc": serverTime(),
		})
	}
	if msg := c.takeReboot(dev.MAC, time.Now()); msg != nil {
		return c.reply(pkt, key, msg)
	}
	if cmd := c.scanTick(ctx, dev, inf, time.Now()); cmd != nil {
		return c.reply(pkt, key, cmd)
	}
	return c.reply(pkt, key, c.noop(ctx, inf))
}

func (c *Controller) notePending(p *inform.Packet, r *http.Request) {
	var inf Inform
	json.Unmarshal(p.Payload, &inf)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pending[p.MAC.String()] = &Pending{MAC: p.MAC.String(), IP: inf.IP, Model: inf.Model, Version: inf.Version,
		InformURL: inf.InformURL, LastSeen: time.Now()}
}

// PendingDevices lists default-key devices seen recently.
func (c *Controller) PendingDevices() []*Pending {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []*Pending
	for _, p := range c.pending {
		if time.Since(p.LastSeen) < time.Hour {
			out = append(out, p)
		}
	}
	return out
}

// handleUnknown: a default-key device we don't know is listed as pending
// (the operator can adopt it) and gets 404, like the UniFi controller.
func (c *Controller) handleUnknown(ctx context.Context, h *inform.Header, r *http.Request) ([]byte, error) {
	def, _ := inform.ParseKey(inform.DefaultAuthKey)
	p, err := h.Decrypt(def)
	if err != nil {
		return nil, httpError{http.StatusNotFound, "unknown device"}
	}
	c.notePending(p, r)
	return nil, httpError{http.StatusNotFound, "unknown device"}
}

// AdoptionEnabled reports whether -allow-adoption is set.
func (c *Controller) AdoptionEnabled() bool { return c.opts.AllowAdoption }
