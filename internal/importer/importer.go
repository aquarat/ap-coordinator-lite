// Package importer loads configuration from the old UniFi controller's
// MongoDB, exported with:
//
//	mongoexport -d unifi -c <collection> --jsonArray -o <collection>.json
//
// for device, wlanconf, networkconf, setting, site and user, plus optionally
// config_meta, version_history and diagnostics_config. See
// docs/existing-controller.md for what those collections hold.
package importer

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/aquarat/ap-coordinator-lite/internal/store"
)

// Result summarises an import.
type Result struct {
	Devices, WLANs, Networks, Settings, Clients int
}

// Volatile device fields: stats the APs re-report on every inform. Dropping
// them keeps the stored device document to configuration and identity.
var volatileDeviceFields = map[string]bool{
	"radio_table_stats": true, "last_seen": true, "connected_at": true, "disconnected_at": true,
	"provisioned_at": true, "quick_scan_state": true, "spectrum_scan_timestamp": true, "ipv6": true,
	"uplink": true, "last_uplink": true, "sys_stats": true, "system-stats": true, "vap_table": true,
}

// FromDir imports every recognised collection export in dir. siteID limits
// site-scoped documents to one site (the old controller's "default" site);
// empty means the site named "default".
func FromDir(ctx context.Context, st *store.Store, dir string) (*Result, error) {
	res := &Result{}

	sites, err := load(filepath.Join(dir, "site.json"))
	if err != nil {
		return nil, err
	}
	siteID := ""
	for _, s := range sites {
		if s.String("name") == "default" {
			siteID = s.String("_id")
			// Kept for unifi.anonymous_site_id / unifi.siteid in system_cfg.
			if err := st.PutSetting(ctx, "_site", s); err != nil {
				return nil, err
			}
		}
	}
	if siteID == "" {
		return nil, fmt.Errorf("import: no site named default in site.json")
	}
	inSite := func(d store.Doc) bool { s := d.String("site_id"); return s == "" || s == siteID }

	devs, err := load(filepath.Join(dir, "device.json"))
	if err != nil {
		return nil, err
	}
	// config_meta: the per-AP table of VAP interface names and section
	// indices (docs/system-cfg.md §3). Must be preserved exactly, or the APs
	// rename their interfaces on the first provisioning.
	metas := map[string]store.Doc{}
	if ms, err := loadOptional(filepath.Join(dir, "config_meta.json")); err != nil {
		return nil, err
	} else {
		for _, m := range ms {
			if inSite(m) {
				delete(m, "_id")
				metas[strings.ToLower(m.String("mac"))] = m
			}
		}
	}
	// Controller identity, echoed in every system_cfg (unifi.version,
	// unifi.anonymous_controller_id/reporterid). Keeping the old values
	// keeps the first managed provisioning byte-identical.
	ctrl := store.Doc{}
	if vh, err := loadOptional(filepath.Join(dir, "version_history.json")); err != nil {
		return nil, err
	} else {
		for _, v := range vh { // last entry is the current version
			ctrl["version"] = v.String("version")
		}
	}
	if dc, err := loadOptional(filepath.Join(dir, "diagnostics_config.json")); err != nil {
		return nil, err
	} else {
		for _, d := range dc {
			for _, line := range strings.Split(d.String("system_config"), "\n") {
				if v, ok := strings.CutPrefix(line, "unifi.anonymous_controller_id="); ok {
					ctrl["anonymous_controller_id"] = strings.TrimSpace(v)
				}
			}
		}
	}
	if len(ctrl) > 0 {
		if err := st.PutSetting(ctx, "_controller", ctrl); err != nil {
			return nil, err
		}
	}
	for _, d := range devs {
		if !inSite(d) || d.String("mac") == "" {
			continue
		}
		for k := range volatileDeviceFields {
			delete(d, k)
		}
		if m := metas[strings.ToLower(d.String("mac"))]; m != nil {
			d["config_meta"] = map[string]any(m)
		}
		dev := &store.Device{
			MAC:        strings.ToLower(d.String("mac")),
			Name:       d.String("name"),
			Model:      d.String("model"),
			AuthKey:    strings.ToLower(d.String("x_authkey")),
			Adopted:    d.Bool("adopted", false),
			Mode:       store.ModeProxy,
			Doc:        d,
			CfgVersion: d.String("cfgversion"),
			IP:         d.String("ip"),
			Version:    d.String("version"),
		}
		// Preserve volatile state the store already has (last inform etc.).
		if old, err := st.Device(ctx, dev.MAC); err == nil && old != nil {
			dev.Mode = old.Mode
			dev.LastInform, dev.LastSeen, dev.ReportedCfgVersion = old.LastInform, old.LastSeen, old.ReportedCfgVersion
			// Keep ap-coordinator-lite's own cfgversion once it has generated one.
			if old.CfgHash != "" {
				dev.CfgVersion, dev.CfgHash = old.CfgVersion, old.CfgHash
			}
		}
		if err := st.PutDevice(ctx, dev); err != nil {
			return nil, err
		}
		res.Devices++
	}

	for _, c := range []struct {
		file string
		put  func(context.Context, store.Object) error
		n    *int
	}{
		{"wlanconf.json", st.PutWLAN, &res.WLANs},
		{"networkconf.json", st.PutNetwork, &res.Networks},
	} {
		docs, err := load(filepath.Join(dir, c.file))
		if err != nil {
			return nil, err
		}
		for _, d := range docs {
			if !inSite(d) {
				continue
			}
			if err := c.put(ctx, store.Object{ID: d.String("_id"), Name: d.String("name"), Doc: d}); err != nil {
				return nil, err
			}
			*c.n++
		}
	}

	settings, err := load(filepath.Join(dir, "setting.json"))
	if err != nil {
		return nil, err
	}
	for _, d := range settings {
		key := d.String("key")
		if key == "" || !inSite(d) {
			continue
		}
		if err := st.PutSetting(ctx, key, d); err != nil {
			return nil, err
		}
		res.Settings++
	}

	// Clients: only the owner-curated fields matter (names, notes, AP lock,
	// block). Everything else is re-learnt from the APs.
	users, err := load(filepath.Join(dir, "user.json"))
	if err != nil {
		return nil, err
	}
	for _, u := range users {
		if !inSite(u) || u.String("mac") == "" {
			continue
		}
		c := &store.Client{
			MAC:       strings.ToLower(u.String("mac")),
			Name:      u.String("name"),
			Hostname:  u.String("hostname"),
			Note:      u.String("note"),
			Blocked:   u.Bool("blocked", false),
			FirstSeen: int64(u.Int("first_seen", 0)),
			LastSeen:  int64(u.Int("last_seen", 0)),
			LastIP:    u.String("last_ip"),
			LastAPMAC: u.String("last_uplink_mac"),
			LastRadio: u.String("last_radio"),
		}
		if u.Bool("fixed_ap_enabled", false) {
			c.FixedAPMAC = u.String("fixed_ap_mac")
		}
		if err := st.PutClient(ctx, c); err != nil {
			return nil, err
		}
		res.Clients++
	}
	return res, nil
}

func loadOptional(path string) ([]store.Doc, error) {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return nil, nil
	}
	return load(path)
}

func load(path string) ([]store.Doc, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("import: %w", err)
	}
	var arr []any
	if err := json.Unmarshal(raw, &arr); err != nil {
		return nil, fmt.Errorf("import %s: %w", filepath.Base(path), err)
	}
	var out []store.Doc
	for _, x := range arr {
		if m, ok := unEJSON(x).(map[string]any); ok {
			out = append(out, store.Doc(m))
		}
	}
	return out, nil
}

// unEJSON turns MongoDB Extended JSON wrappers into plain values:
// {"$oid": h} -> h, {"$numberLong": "n"} -> n, {"$date": ...} -> ms,
// {"$binary": {...}} -> base64 string.
func unEJSON(v any) any {
	switch t := v.(type) {
	case map[string]any:
		if len(t) == 1 {
			for k, inner := range t {
				switch k {
				case "$oid":
					return inner
				case "$numberLong", "$numberInt", "$numberDouble", "$numberDecimal":
					if s, ok := inner.(string); ok {
						if f, err := strconv.ParseFloat(s, 64); err == nil {
							return f
						}
					}
					return inner
				case "$date":
					if m, ok := inner.(map[string]any); ok {
						return unEJSON(m)
					}
					return inner
				case "$binary":
					if m, ok := inner.(map[string]any); ok {
						return m["base64"]
					}
					return inner
				}
			}
		}
		for k, x := range t {
			t[k] = unEJSON(x)
		}
		return t
	case []any:
		for i, x := range t {
			t[i] = unEJSON(x)
		}
		return t
	}
	return v
}
