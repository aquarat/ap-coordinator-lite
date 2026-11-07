package controller

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/aquarat/ap-coordinator-lite/internal/inform"
	"github.com/aquarat/ap-coordinator-lite/internal/store"
)

// Adoption, following docs/protocol.md §6.5.
//
// EXPERIMENTAL AND UNTESTED: no spare device has been available to verify
// this (see docs/notes.md). The flow:
//
//  1. An unknown MAC informs with the default key: it is listed as pending
//     and gets 404 (handleUnknown).
//  2. The operator clicks Adopt (StartAdoption, needs -allow-adoption): the
//     device is created with a fresh authkey, doc["adopting"]=true, mode
//     observe.
//  3. Its next default-key inform gets setparam{mgmt_cfg with authkey=<new>
//     and use_aes_gcm=true}, encrypted with the default key in the cipher
//     mode the device used (adoptReply).
//  4. When an inform decrypts with the new key, adoption is complete
//     (finishAdoption). The device stays in observe until the operator
//     chooses managed, which provisions it.

// StartAdoption creates the device record for a pending MAC.
func (c *Controller) StartAdoption(ctx context.Context, mac string) error {
	if !c.opts.AllowAdoption {
		return fmt.Errorf("adoption is disabled (start with -allow-adoption; experimental)")
	}
	mac = strings.ToLower(mac)
	c.mu.Lock()
	p := c.pending[mac]
	c.mu.Unlock()
	if p == nil {
		return fmt.Errorf("%s is not a pending device", mac)
	}
	if d, err := c.st.Device(ctx, mac); err != nil {
		return err
	} else if d != nil {
		return fmt.Errorf("%s is already known", mac)
	}
	keyb := make([]byte, 16)
	if _, err := rand.Read(keyb); err != nil {
		return err
	}
	dev := &store.Device{
		MAC: mac, Name: p.Model + " " + mac[9:], Model: p.Model,
		AuthKey: hex.EncodeToString(keyb),
		Mode:    store.ModeObserve,
		Doc: store.Doc{"mac": mac, "model": p.Model, "type": "uap", "adopting": true,
			"adopted_at": time.Now().Unix(), "inform_url": p.InformURL},
		IP: p.IP, Version: p.Version,
	}
	if err := c.st.PutDevice(ctx, dev); err != nil {
		return err
	}
	c.st.Audit(ctx, "controller", "adopt start (experimental)", mac+" "+p.Model)
	c.log.Warn("EXPERIMENTAL adoption started", "mac", mac, "model", p.Model, "ip", p.IP)
	return nil
}

func adopting(d *store.Device) bool { return d.Doc.Bool("adopting", false) }

// adoptReply answers a default-key inform from a device being adopted.
func (c *Controller) adoptReply(ctx context.Context, dev *store.Device, p *inform.Packet, def []byte) ([]byte, error) {
	var inf Inform
	json.Unmarshal(p.Payload, &inf)
	host := informHost(inf.InformURL, dev)
	mgmt := AdoptMgmtCfg(host, dev.AuthKey, NewCfgVersion())
	c.log.Warn("EXPERIMENTAL adoption: sending authkey", "mac", dev.MAC, "gcm", p.GCM())
	c.st.Audit(ctx, "controller", "adopt authkey sent (experimental)", dev.MAC)
	msg := map[string]any{"_type": "setparam", "mgmt_cfg": mgmt, "server_time_in_utc": serverTime()}
	b, err := json.Marshal(msg)
	if err != nil {
		return nil, err
	}
	// Same cipher mode as the request, default key (protocol.md §6.1).
	flags := inform.FlagEncrypted | (p.Flags & inform.FlagAESGCM)
	return inform.Encode(&inform.Packet{MAC: p.MAC, Flags: flags, Payload: b}, def)
}

// finishAdoption runs when an adopting device first informs with its new key.
func (c *Controller) finishAdoption(ctx context.Context, dev *store.Device) {
	delete(dev.Doc, "adopting")
	dev.Doc["adoption_completed"] = true
	dev.Adopted = true
	if err := c.st.PutDevice(ctx, dev); err != nil {
		c.log.Error("finish adoption", "err", err)
		return
	}
	c.st.Audit(ctx, "controller", "adopt complete (experimental)", dev.MAC)
	c.log.Warn("EXPERIMENTAL adoption complete; device is in observe mode", "mac", dev.MAC)
}

// AdoptMgmtCfg is the mgmt_cfg sent during adoption: the controller's
// standard lines plus authkey (protocol.md §4.1, §6.2 step 3). No "mgmt."
// prefix on the wire.
func AdoptMgmtCfg(host, authkey, cfgversion string) string {
	var b strings.Builder
	for _, kv := range [][2]string{
		{"capability", "notif,notif-assoc-stat"},
		{"selfrun_guest_mode", "pass"},
		{"cfgversion", cfgversion},
		{"led_enabled", "true"},
		{"stun_url", "stun://" + host + ":3478/"},
		{"mgmt_url", "https://" + host + ":8443/manage/site/default"},
		{"authkey", authkey},
		{"use_aes_gcm", "true"},
		{"report_crash", "true"},
	} {
		b.WriteString(kv[0] + "=" + kv[1] + "\n")
	}
	return b.String()
}

// informHost is the host the device used to reach us.
func informHost(informURL string, dev *store.Device) string {
	for _, s := range []string{informURL, dev.Doc.String("inform_url")} {
		if u, err := url.Parse(s); err == nil && u.Hostname() != "" {
			return u.Hostname()
		}
	}
	return "unifi"
}
