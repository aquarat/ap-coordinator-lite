package cfggen

import (
	"fmt"

	"github.com/aquarat/ap-coordinator-lite/internal/store"
)

// config_meta (docs/system-cfg.md §3): the per-AP table that pins every VAP
// interface name (wifiXapN), section index and bridge/netconf index. It is
// stored, not computed, so it has to be carried over from the old
// controller exactly, or the AP would rename its interfaces.

func metaDoc(d store.Doc) store.Doc {
	if m, ok := d["config_meta"].(map[string]any); ok {
		return store.Doc(m)
	}
	return store.Doc{}
}

func lowest(used map[int]bool) int {
	for i := 0; ; i++ {
		if !used[i] {
			return i
		}
	}
}

// applyWirelessMeta reuses stored entries
// keyed by (WLAN id, radio) and allocates the lowest free indices for new
// ones. New allocations are deterministic given the stored table and the
// WLAN order; see NewMetaEntries for persisting them.
func applyWirelessMeta(c caps, _ []store.Doc, meta store.Doc, wlans []*wlan) ([]any, error) {
	wantFlags := 0
	if c.qcaVapNomenclatureV2() {
		wantFlags = 1
	}
	var stored []store.Doc
	if meta.Int("flags", -1) == wantFlags {
		stored = meta.Docs("wireless")
	}
	type entry struct {
		key, radio, dev          string
		vap, vapOnRadio, section int
		first, hasMld            bool
		mld                      int
	}
	usedVap, usedSec := map[int]bool{}, map[int]bool{0: true}
	for _, e := range stored {
		usedSec[e.Int("section_index", 0)] = true
	}
	usedOnRadio := map[string]map[int]bool{}
	onRadio := func(r string) map[int]bool {
		if usedOnRadio[r] == nil {
			usedOnRadio[r] = map[int]bool{}
		}
		return usedOnRadio[r]
	}
	usedMld := map[string]int{}
	var mldOrder []string
	entries := make([]*entry, len(wlans))
	keyOf := func(w *wlan) string {
		if w.id != "" {
			return w.id
		}
		return w.d.String("name")
	}
	for k, w := range wlans {
		key := keyOf(w)
		for _, e := range stored {
			if e.String("id_or_name") == key && e.String("radio_name") == w.radioName && e.Int("flags", 0) == 0 {
				en := &entry{key: key, radio: w.radioName, dev: e.String("device_name"),
					vap: e.Int("vap_index", 0), vapOnRadio: e.Int("vap_index_on_radio", 0),
					section: e.Int("section_index", 0), first: e.Bool("first_on_radio", false)}
				if _, ok := e["mld_index"]; ok {
					en.hasMld, en.mld = true, e.Int("mld_index", 0)
					if _, seen := usedMld[key]; !seen {
						usedMld[key] = en.mld
						mldOrder = append(mldOrder, key)
					}
				}
				entries[k] = en
				usedVap[en.vap] = true
				onRadio(w.radioName)[en.vapOnRadio] = true
				usedSec[en.section] = true
				break
			}
		}
	}
	isNew := make([]bool, len(wlans))
	for k, w := range wlans {
		if entries[k] != nil {
			continue
		}
		isNew[k] = true
		key := keyOf(w)
		vi, vr, si := lowest(usedVap), lowest(onRadio(w.radioName)), lowest(usedSec)
		en := &entry{key: key, radio: w.radioName, dev: fmt.Sprintf("%sap%d", w.radioName, vi),
			vap: vi, vapOnRadio: vr, section: si}
		if c.supportsMlo() && w.d.Bool("mlo_enabled", false) {
			if m, ok := usedMld[key]; ok {
				en.mld = m
			} else {
				vals := map[int]bool{}
				for _, v := range usedMld {
					vals[v] = true
				}
				en.mld = lowest(vals)
				usedMld[key] = en.mld
			}
			en.hasMld = true
		}
		entries[k] = en
		usedVap[vi], onRadio(w.radioName)[vr], usedSec[si] = true, true, true
	}
	for _, e := range entries {
		anyZero := false
		for _, x := range entries {
			if x.radio == e.radio && x.vapOnRadio == 0 {
				anyZero = true
			}
		}
		if anyZero {
			e.first = e.vapOnRadio == 0
		}
	}
	var added []any
	for k, w := range wlans {
		e := entries[k]
		w.athdev, w.vapIdxOnRadio, w.sectionIndex, w.firstOnRadio = e.dev, e.vapOnRadio, e.section, e.first
		w.hasMld, w.mldIndex = e.hasMld, e.mld
		if isNew[k] {
			m := map[string]any{"id_or_name": e.key, "radio_name": e.radio, "device_name": e.dev,
				"vap_index": e.vap, "vap_index_on_radio": e.vapOnRadio, "section_index": e.section,
				"flags": 0, "first_on_radio": e.first, "station_mode": false}
			if e.hasMld {
				m["mld_index"] = e.mld
			}
			added = append(added, m)
		}
	}
	return added, nil
}

// applyBridgeMeta pins bridge and bridge-port indices.
func applyBridgeMeta(meta store.Doc, bridges []*bridge) (addedIdx, addedPorts []any) {
	storedBI := meta.Docs("bridge_index")
	used := map[int]bool{0: true}
	assigned := map[*bridge]bool{}
	for _, b := range bridges {
		for _, e := range storedBI {
			if e.String("bridge_name") == b.name {
				b.sectionIndex = e.Int("section_index", 0)
				used[b.sectionIndex] = true
				assigned[b] = true
				break
			}
		}
	}
	for _, b := range bridges {
		if !assigned[b] {
			b.sectionIndex = lowest(used)
			used[b.sectionIndex] = true
			addedIdx = append(addedIdx, map[string]any{"bridge_name": b.name, "section_index": b.sectionIndex})
		}
	}
	storedBP := meta.Docs("bridge_port")
	for _, b := range bridges {
		usedP := map[int]bool{0: true}
		var matched [][2]any
		var fresh []string
		// Known ports in stored-table order (stable once saved), then new
		// ones in deploy order.
		inUse := map[string]bool{}
		for _, p := range b.ports {
			inUse[p] = true
		}
		known := map[string]bool{}
		for _, e := range storedBP {
			p := e.String("device_name")
			if e.String("bridge_name") == b.name && inUse[p] && !known[p] {
				pi := e.Int("port_index", 0)
				matched = append(matched, [2]any{p, pi})
				usedP[pi] = true
				known[p] = true
			}
		}
		for _, p := range b.ports {
			if !known[p] {
				fresh = append(fresh, p)
			}
		}
		for _, p := range fresh {
			pi := lowest(usedP)
			usedP[pi] = true
			matched = append(matched, [2]any{p, pi})
			addedPorts = append(addedPorts, map[string]any{"bridge_name": b.name, "device_name": p, "port_index": pi})
		}
		b.portsMeta = matched
	}
	return
}

// netconfMeta pins netconf.N indices by interface name.
func netconfMeta(meta store.Doc, names []string) (map[string]int, []any) {
	stored := meta.Docs("netconf")
	idx, used := map[string]int{}, map[int]bool{0: true}
	for _, n := range names {
		for _, e := range stored {
			if e.String("device_name") == n {
				idx[n] = e.Int("section_index", 0)
				used[idx[n]] = true
				break
			}
		}
	}
	var added []any
	for _, n := range names {
		if _, ok := idx[n]; !ok {
			idx[n] = lowest(used)
			used[idx[n]] = true
			added = append(added, map[string]any{"device_name": n, "section_index": idx[n]})
		}
	}
	return idx, added
}

// mergedMeta is the stored table plus this render's new allocations, in
// the stored format, so they stay fixed once pushed to the AP.
func mergedMeta(meta store.Doc, flags int, wireless, bridgeIdx, bridgePorts, netconf []any) map[string]any {
	out := map[string]any{}
	for k, v := range meta {
		out[k] = v
	}
	out["flags"] = flags
	add := func(k string, extra []any) {
		var l []any
		if cur, ok := meta[k].([]any); ok {
			l = append(l, cur...)
		}
		out[k] = append(l, extra...)
	}
	add("wireless", wireless)
	add("bridge_index", bridgeIdx)
	add("bridge_port", bridgePorts)
	add("netconf", netconf)
	return out
}
