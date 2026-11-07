# `system_cfg` for UAPs: the format, key by key

This document describes the `system_cfg` text that UniFi access points accept from their
controller, key by key: what each section and line means, the order lines come in, and how
ap-coordinator-lite generates each one from its settings (`internal/cfggen`).

It was written from observation. The reference was the running `/tmp/system.cfg` of two
U7 Pro Max APs (firmware **8.7.11.19419**) that were being managed by UniFi Network
Application **10.6.109**, together with the settings that controller held for them. The
controller's own stored copy of each config was identical to the AP's file, line for line.
Verified 2026-11-05.

Status: complete for every line those two APs receive. ap-coordinator-lite's generator
reproduced both real files exactly, with the same lines in the same order (2052/2052
lines; see [Verification](#11-verification)).

Secrets are written as `<redacted>` here. Site names, SSIDs and addresses are examples.

## 0. Conventions

* **[inferred]** marks anything not directly confirmed: a value we know only from the
  output (for example a per-model constant), an ordering assumption, or behaviour of a
  branch no real file exercised.
* Each line is either a header comment (`# unifi`), or `key=value`. A section whose option
  is unset produces **no line at all** (not an empty value). Nothing is sorted: **line
  order matters** and is described per section. If a key would be written twice, it keeps
  its first position.
* `en(x)` below means `enabled`/`disabled`, and `tf(x)` means `true`/`false`.
* Settings named `setting[key].field` are site settings by `key` (as stored by the UniFi
  controller and imported by ap-coordinator-lite), with `super_*` keys for controller-wide
  ones.

### Which format a UAP uses

This document covers the QCA-based UAPs (the family the U7 Pro Max belongs to). They name
radios `wifiN` and VAPs `wifiXapN` with per-device VAP indexes. Other chipsets use other
naming (`athN`, for example) and are not covered.

A provisioning reply carries three separate texts:

* `system_cfg`: the subject of this document.
* `mgmt_cfg`: a short management block (see [section 10](#10-cfgversion-mgmt_cfg-blocked_sta)).
* `blocked_sta`: blocked client MACs, a separate setparam field, not part of `system_cfg`.

## 1. Section order

Sections appear in this order for a non-Element UAP. "Header" is the literal comment line.
Sections marked *(no header)* append to the previous one.

| # | Header line | Written when | Present here |
|---|---|---|---|
| 1 | `# unifi` | always (ends with `unifi.cfgcap_info`) | yes |
| 2 | `# system` | always | yes |
| 3 | `# users` | always | yes |
| 4 | *(no header)* `ledbar.*` | the model has an LED bar | yes |
| 5 | `# mlo` | a VAP has an MLD | yes |
| 6 | radsec certs (no header) | the model supports RadSec | no |
| 7 | `# wlans (radio)` (radio.\*, aaa.\*, wireless.\*) | always | yes |
| 7a | mac-based VLAN `aaa.N.accept_mac` (no header) | MAC-based VLANs | no |
| 7b | `# mesh` | always | yes |
| 7c | `# bandsteering` | wifi_caps bit 4 | yes |
| 7d | `# airtime fairness` | wifi_caps bit 32 | no |
| 7e | `# stamgr` | always | yes |
| 8 | `# connectivity` | always | yes |
| 9 | `# vlan` | always | yes |
| 10 | `# bridge` | always | yes |
| 11 | `# mark` | QoS mark bits supported | yes |
| 12 | `# qos` | always | yes |
| 13 | `#bonding` (no space) | always | yes |
| 14 | `# netconf` | always | yes |
| 15 | `# mac acl` | always | yes |
| 16 | `# dhcpc` | always | yes |
| 17 | `# route` | always | yes |
| 18 | `# resolv` | always | yes |
| 19 | `# ebtables` | always | yes |
| 20 | `# iptables` | always | yes |
| 21 | `# redirector` | always | yes |
| 22 | `# ipset` | always | yes |
| 23 | `# dnsmasq` | always | yes |
| 24 | `# syslog` (+ `netconsole.*`) | always | yes |
| 25 | baresip (no header) | hardware with baresip | no |
| 26 | `# sshd` | always | yes |
| 27 | snmp (no header) | `setting[snmp].enabled` | no |
| 28 | `# ntpclient` | always | yes |
| 29 | `# switch` | fw_caps bit 16 | yes |
| 30 | mdns-sd (no header) | mDNS-SD bridge feature | no |
| 31 | LCM | hardware with an LCM | no |
| 32 | `# pathmon` | fw3_caps bit 64 | yes |
| 33 | `# cron` | a job exists | yes |
| 34 | `# walled garden` | no ipset support | no |
| 35 | LTE | LTE hardware | no |
| 36 | `# DPI Fingerprint` | always (header; lines only with a UniFi OS gateway) | header only |
| 37 | `# misc` | always | yes |

After `# misc`, the UniFi controller appends any raw site-level override lines
(`config.system_cfg.1..n`, then `config.system_cfg.<mac-without-colons>.1..n`) from its
`config.properties` file. This site had none, and ap-coordinator-lite does not support them.
The text ends with `\n`.

The VAP/bridge/netconf index table is persisted per AP as part of generation (see
[section 3](#3-index-allocation-config_meta)).

## 2. Device capability bits that matter

The format branches on device capability bits that the AP reports. For these APs the
values are `wifi_caps=0xe97ebedd`, `wifi_caps2=0x6ffd`, `fw_caps=0xe7fcfebf` and
`fw3_caps=0xce`. Some properties come from a per-model table that the controller does not
store in its database; the values below for those are inferred from the output.

| Capability | Test | U7 Pro Max |
|---|---|---|
| vwire / mesh v3 | wifi_caps 1 / (1 and 2048) | yes / yes |
| band steering / VAP-based band steering | wifi_caps 4 / 8 | yes / yes |
| airtime fairness config | wifi_caps 32 | **no** |
| BGA filter (`wireless.N.bga_filter`) | wifi_caps 64 | yes |
| Element | wifi_caps 32768 | yes |
| station only | wifi_caps 33554432 | no |
| low performance mode (`radio.lowpfmode`) | wifi_caps 67108864 | no |
| QCA VAP nomenclature v2 (`wifiXapN` names) | wifi_caps 536870912 | yes |
| PSC channels only in 6 GHz ACS | wifi_caps 1073741824 | yes |
| MLO | wifi_caps2 1 | yes |
| green AP / ACS with DFS | wifi_caps2 4 / 16 | yes / yes |
| assisted roaming (btm_disassoc) | wifi_caps2 32 | yes |
| advertise device name in beacon | wifi_caps2 64 | yes |
| multicast suppressor | wifi_caps2 4194304 | no |
| SHA-512 password | fw_caps 1024 | yes |
| switch section | fw_caps 16 | yes |
| ipset | fw_caps 262144 | yes |
| syslog encryption | fw_caps 16777216 | yes |
| multicast inspect | fw3_caps 128 | yes |
| path monitoring | fw3_caps 64 | yes |
| DNS assistance | fw3_caps 8 | yes |
| LED bar, analytics toggle, QoS mark bits, SSH | model table | yes **[inferred]** |
| LED colour control, QCA "full apply" platform, open hostapd, RadSec, MAC-based VLANs | model table / feature | no **[inferred]** |
| Per-radio `radio_caps2` | 1 = SAE, 2 = FT with SAE, 4 = WPA3-192, 8 = OWE, 1024 = MLO-mesh | ng 31, na 1311, 6e 1055 |

## 3. Index allocation (`config_meta`)

This is the answer to "why does Upstairs put HomeNet on wifi0ap6 while Downstairs puts it
on wifi0ap1".

All the per-interface numbers are **persisted state**, not derived from current config:

* VAP device names (`wifiXapN`)
* `aaa.N` / `wireless.N` section indexes
* `radio.R.virtual.K`
* `bridge.B` and `bridge.B.port.P`
* `netconf.N`

The UniFi controller keeps them in its **`config_meta`** collection, one document per AP
(`mac`, `site_id`, `flags`). ap-coordinator-lite imports these documents and keeps them in
the same shape. The document has four arrays:

| Array | Fields | Key used to match an entry | What it fixes |
|---|---|---|---|
| `wireless` | id_or_name, radio_name, device_name, vap_index, vap_index_on_radio, section_index, flags, first_on_radio, station_mode, mld_index? | (wlanconf `_id`, or `name` for synthetic WLANs) + radio_name + flags | athdev, `aaa.N`/`wireless.N` N, `radio.R.virtual.K` K, primary VAP, `mldN` |
| `bridge_index` | bridge_name, section_index | bridge_name | `bridge.N` |
| `bridge_port` | bridge_name, device_name, port_index | bridge_name + device_name | `bridge.N.port.P` and port **order** |
| `netconf` | device_name, section_index | device_name | `netconf.N` |

`flags` on the document is the sum of device features: 1 = QCA VAP nomenclature v2. A
stored document whose `flags` differ from the device's is ignored entirely. The per-WLAN
`flags` is 1 only for an OWE-transition supplement VAP.

### Algorithm

1. Build the list of WLANs to deploy, in deploy order (see [section 4](#4-which-wlans-go-on-which-radio-deploy-order)).
2. For each WLAN, reuse the stored `wireless` entry that matches (id, radio_name, flags).
   Mark its vap_index, vap_index_on_radio (per radio) and section_index as used.
   * The section_index "used" set **also starts with 0 and every section_index in the stored
     document**, including stale entries for WLANs that no longer deploy. So a freed
     section index is not reused in the same generation.
   * vap_index and vap_index_on_radio start empty, so stale entries do not block those.
3. For each WLAN without an entry, in deploy order:
   * `vap_index` = the lowest integer ≥ 0 not used on any radio.
   * `vap_index_on_radio` = the lowest not used on this radio.
   * `section_index` = the lowest ≥ 1 not used.
   * `device_name` = `radio_name + "ap" + vap_index`. Without nomenclature v2 it is
     `ath<idx>`; a wds uplink is `vwiresta<idx>`, a wds downlink `vwireap<idx>`.
   * `mld_index` (only if the device supports MLO and the WLAN has `mlo_enabled`) = the
     same index already used by this WLAN on another radio, else the lowest unused,
     starting at 0.
4. `first_on_radio`: if any VAP on a radio has `vap_index_on_radio==0`, that VAP is first,
   and only that one.
5. Copy the results onto the WLANs: `athdev`, `vapIdxOnRadio`, `section_index`,
   `first_on_radio`, `mld_index`. The resulting entries (stale ones dropped) are saved
   back at the end of generation.

Bridges and netconf work the same way. Each uses a "used" set seeded with `{0}` plus the
matched entries, and assigns the lowest free number to anything new.

* Bridge port numbering is per bridge.
* The bridge ports list is **replaced by the stored list order**: matched entries first, in
  deploy order, then new entries, in deploy order. For these files that is the same as
  deploy order.

### The two APs' tables

These are the tables the two reference APs had (SSIDs renamed).

**Upstairs (…:10:2e):**

| WLAN | wifi0 (2.4) | wifi1 (5) | wifi2 (6) |
|---|---|---|---|
| HomeNet6 (MLO, mld 0) | ap0, on-radio 0, sec 1 | ap2, 0, sec 3 | ap4, 0, sec 5 |
| element | ap1, 1, sec 2 | ap3, 1, sec 4 | ap5, 1, sec 6 |
| HomeNet | ap6, 2, sec 7 | ap7, 2, sec 8 | (not on 6 GHz) |
| HomeIoT | ap8, 3, sec 9 | (2.4 only) | |

The other Upstairs arrays:

* `netconf`: br0 1, eth0 2, wifi0ap0 3, wifi0ap1 4, wifi1ap2 5, wifi1ap3 6, wifi2ap4 7,
  wifi2ap5 8, wifi0ap6 9, wifi1ap7 10, mld0 11, wifi0ap8 12, br0.101 13, eth0.101 14,
  wifi0ap1.101 15.
* `bridge_port` on br0: eth0 1, mld0 2, wifi0ap1 3, wifi1ap3 5, wifi2ap5 7, wifi0ap6 8,
  wifi1ap7 9. Ports 4 and 6 are free.
* `bridge_port` on br0.101: wifi0ap8 1, eth0.101 2, wifi0ap1.101 3.

**Downstairs (…:20:aa):**

| WLAN | wifi0 | wifi1 | wifi2 |
|---|---|---|---|
| HomeNet6 (mld 0) | ap0, 0, sec 1 | ap3, 0, sec 4 | ap7, 0, sec 8 |
| HomeNet | ap1, 1, sec 2 | ap4, 1, sec 5 | |
| element | ap2, 2, sec 3 | ap5, 2, sec 6 | ap8, 1, sec 9 |
| HomeIoT | ap6, 3, sec 7 | | |

Downstairs's `netconf`: br0 1, eth0 2, wifi0ap0 3, wifi0ap1 4, wifi0ap2 5, wifi1ap3 6, wifi1ap4 7,
wifi1ap5 8, mld0 9, wifi2ap7 10, wifi2ap8 11, wifi0ap6 12, br0.101 13, eth0.101 14,
wifi0ap2.101 15.

### Why they differ

The difference is purely allocation history **[inferred]**:

* **Upstairs.** Its table was first built while only HomeNet6 and element existed.
  Fresh allocation in deploy order (HomeNet6 before element, radios wifi0..2) gives exactly
  ap0..ap5. HomeNet, created later, then took 6 and 7, and HomeIoT took 8.
* **Downstairs.** It was adopted later, when HomeNet already existed. That gives wifi0
  HomeNet6/HomeNet/element = ap0/1/2 and wifi1 = ap3/4/5. Its 6 GHz VAPs were allocated
  *after* HomeIoT took vap 6. But Downstairs's netconf numbers show the 6 GHz VAPs held netconf
  10/11 before HomeIoT got 12, so there were extra add/remove steps. The history cannot be
  fully reconstructed.

**A controller taking over must import `config_meta` verbatim** (or the equivalent per-AP
table) and apply the allocation rules above for anything new. ap-coordinator-lite does
this. Renumbering is safe for hostapd, but it changes interface names and causes a full
Wi-Fi restart on the AP.

## 4. Which WLANs go on which radio; deploy order

1. **Radios.** These are `device.radio_table` entries, sorted by `name` (wifi0, wifi1,
   wifi2). A 6E radio is skipped if the country has no 6 GHz channels. `radio.R` is the
   1-based position in this order. The `phyname` is `name`.
2. **WLAN candidates.** These are the site's `wlanconf` with `enabled=true`, in the
   database's **natural order**. For this site that equals `_id` order **[inferred]**.

   A WLAN is kept if any of its `ap_group_ids` is one of this AP's AP groups (`apgroup`
   "All APs"). The Element WLAN has no `ap_group_ids`, so it is dropped here and added back
   in step 4.
3. **Per radio.** A WLAN goes on a radio if the radio's band is in `wlan_bands`: `2g`→ng,
   `5g`→na, `6g`→6e. A missing or empty `wlan_bands` means **`[2g, 5g]`**. The legacy
   single-valued `wlan_band` is not used.
4. If `setting[element_adopt].enabled` and the device supports Element (wifi_caps 32768),
   **the Element WLAN** (`attr_hidden_id=element_wlan`) is appended to **every** radio,
   including 6 GHz, after the normal WLANs.
5. A vport (wds uplink) or vwire (mesh downlink) WLAN would be inserted here when mesh is
   active. Mesh is not active: every `radio_table[].vwire_enabled` is false and
   `vwire_table` is empty.
6. Each (WLAN, radio) pair is adapted to the radio, using its `radio_caps2`:
   * Disabled WLANs are dropped.
   * For WPA-PSK:
     * If `wpa3_support` and the radio lacks SAE: keep it only in transition mode, then
       downgrade to WPA2 (`wpa3_support=false`).
     * If transition mode on a 6E radio: force WPA3-only and `pmf_mode=required`.
     * If FT-with-SAE (bit 2) is missing: clear `fast_roaming_enabled` and
       `wpa3_fast_roaming`.
     * Any WPA3 WLAN gets `wpa_mode=wpa2`.
   * OPEN/OWE, EAP, 192-bit and OSEN have their own rules. All set
     `fast_roaming_enabled=false` for open.
   * PPSK/UID WLANs are dropped if wifi_caps 1048576 is missing.

   The copy gets `radio` (the radio_table entry), `radio_name`, `radio_nx` (band) and
   `parent` (phy).

Result for both APs: wifi0 gets [HomeNet6, HomeNet, HomeIoT, element], wifi1 gets
[HomeNet6, HomeNet, element], and wifi2 gets [HomeNet6, element]. This is the emission order
of all per-VAP sections.

**6 GHz security.** A VAP is treated as WPA3 if `wpa3_support` **or** its radio is 6E. So
any PSK WLAN on wifi2 gets the SAE `aaa` block and `wpa.key.1.mgmt=SAE`. That is why the
element WLAN, plain WPA2 in the settings, is SAE on wifi2ap5/wifi2ap8.

PMF is not forced for this case. It still comes from `pmf_mode`, so element's 6 GHz VAP
has `pmf.status=disabled`. The firmware/hostapd presumably enforces PMF for SAE-only on
6 GHz **[inferred]**; not checked. The `wpa3.ft.status` for element is `disabled` because
it has no `fast_roaming_enabled`, and it has no `sae.anti_clogging`/`sae.sync` lines
because those fields are absent.

## 5. Bridges, VLANs and the odd `wifi0ap1.101`

1. `vlandevs = ["eth0"]` (plus `eth1` when `has_eth1`). The management VLAN is off: it
   would be on only if the AP's `mgmt_network_id` network had a different VLAN from the
   default LAN. So each vlandev is added to bridge vlan 0 as a trunk+mgmt port, and to
   `uplink_eth`.
2. **WLAN bridging**, in deploy order, only if the radio's `tx_power_mode != disabled`:
   * The WLAN's VLAN comes from its `networkconf_id` network:
     `vlan = network.vlan if network.vlan_enabled`, else the WLAN's own legacy
     `vlan_enabled`/`vlan` (default 2).
   * Non-VLAN WLANs: port `athdev` goes on bridge 0.
   * VLAN WLANs: port `athdev` goes on bridge `vlan` (`athdev.vlan` instead on
     "QCA full-apply" platforms; not this one), and the VLAN is added to the set of VLANs
     to deploy.
   * MLO WLANs bridge `mld<k>` **once**, instead of each VAP.

   The port also feeds `aaa.N.br.devname`.
3. **Element and VLANs.** The **Element WLAN's 2.4 GHz VAP** (here wifi0ap1 / wifi0ap2) is
   appended to `vlandevs`. That happens when the site gateway is not a UniFi Wi-Fi device
   without wifi_caps2 65536; with no UniFi gateway at all it defaults to true. Element
   devices adopt over that VAP and need every VLAN trunked to them.
4. **VLAN sub-interfaces**: for each VLAN to deploy and each vlandev, `"<dev>.<vlan>"`
   goes on bridge `vlan` and is also listed as a netconf VLAN interface.

   This is why Upstairs has `vlan.2.devname=wifi0ap1`, `bridge.2.port.3=wifi0ap1.101` and
   `netconf.15=wifi0ap1.101`, and Downstairs has the same on wifi0ap2. It comes from HomeIoT's
   VLAN 101 combined with the Element 2.4 GHz VAP being a vlandev.
5. The order of the VLANs to deploy is a hash-set order: bucket order
   (`vlan & (capacity-1)` for VLAN < 65536, capacity 16 until more than 12 VLANs), with
   collisions in insertion order **[inferred]**. This matters only with two or more VLANs.
6. **Bridge names**: `is_mgmt` gives `br0`; else `is_trunk` gives `br-trunk`; else
   `br0.<vlan>`. Bridge order is creation order: vlan 0 first, because eth0 is added first.

## 6. Key reference, in emission order

`d` = device document, `r` = radio_table entry, `w` = transformed WLAN. Defaults are the
values used when a field is absent.

### 6.1 `# unifi`

| Key | Value |
|---|---|
| `unifi.version` | controller version; ap-coordinator-lite uses the version imported from the old controller (default `10.6.109`); keeping it is safe **[inferred]** |
| `unifi.anonymous_controller_id`, `unifi.reporterid` | the controller's `reporter-uuid`; `<uuid>` |
| `unifi.anonymous_site_id` | `site.anonymous_id` |
| `unifi.siteid` | `d.site_id` |
| `unifi.idp` | `en(setting[mgmt].unifi_idp_enabled ?? true)` |
| `unifi.mcip`, `unifi.key` | only if idp: `239.254.127.63`, and `setting[mgmt].x_mgmt_key` (generated as 32 hex characters if empty) `<redacted>` |
| `mgmt.ubic.env` | only if the controller environment is not `prod` |
| `unifi.feature.always_send_crash_logs` | `enabled` |
| `unifi.cfgcap_info` | `0x` + hex of a controller-version capability value; **7** for current controllers (0 or 3 for very old ones) |

### 6.2 `# system`

* `system.analytics.status` is written if supportAnalyticsToggle. The value is `disabled`
  unless `setting[super_mgmt].enable_analytics`.
* `system.monitor.memory.threshold` and `...critical_memory.threshold` come from a
  per-model table. They are not written for U7PROMAX.
* `system.timezone` and `locale.timezone` are both the POSIX string for
  `setting[locale].timezone` (default `UTC`). The POSIX string
  comes from a timezone table keyed by Olson name; if it has no entry, the Olson name is
  used. ap-coordinator-lite only accepts timezones whose string has been verified. Example: `Europe/London` becomes `GMT0BST,M3.5.0,M10.5.0`. Sonic
  firmware gets the Olson name, and some models skip this.
* `system.resetbtn=disabled` is written only if `d.resetbtn_enabled != "on"`.

### 6.3 `# users`

| Key | Value |
|---|---|
| `users.status` | `enabled` |
| `users.1.name` | `setting[mgmt].x_ssh_username`; default `ui` if the model supports the default ui credential, else `ubnt` |
| `users.1.password` | with sha512 support: `setting[mgmt].x_ssh_sha512passwd`, used if it verifies against `x_ssh_password` (crypt). Otherwise it is regenerated as `crypt(x_ssh_password)` with a random `$6$` salt and **saved back**. Without sha512: the same check-or-regenerate against `x_ssh_md5passwd`. With no SSH support: `crypt(pw,"ui")`. `<redacted>` |
| `users.1.status` | `enabled` |
| `users.2.*` | constant: `name=nobody`, `password=x`, `shell=/bin/false`, `status=enabled` |

### 6.4 `ledbar` (if the model has an LED bar)

* `on = !d.disabled && (d.led_override=="on" || (led_override=="default" && setting[mgmt].led_enabled ?? true))`.
  The default `led_override` is `default`.
* `ledbar.status=en(on)` and `ledbar.persistent=true` are always written.
* If on: `ledbar.brightness = 255*(d.led_override_color_brightness ?? 100)/100` (integer
  division) and `ledbar.active=3`.
* `ledbar.color.1.{color=3,r,g,b}` from `led_override_color` is written only with
  supportsLedColorControl, which the U7PM lacks.

Upstairs has `on` → status enabled, brightness 255. Downstairs has `off` → status disabled and
only `persistent`.

### 6.5 `# mlo`

Written only if supportsMlo and some VAP has `mlo_enabled` and an `mld_index`. Lines:
`mlo.status=enabled`, then for each distinct `mld_index` k, ascending:
`mlo.(k+1).devname=mld<k>` and `mlo.(k+1).mode=master` (`managed` for a `vport-` WLAN).

### 6.6 `# wlans (radio)`: global lines

These come in this order:

* `radio.status=enabled`. With an empty radio_table it is `disabled`, plus the header
  `# no wlan provisioned as no radio found`.
* `radio.countrycode=setting[country].code` (default `840`).
* `radio.afc=enabled` if AFC is enabled for the country.
* `radio.lowpfmode` if supported.
* `aaa.status=enabled`, then `wireless.status=enabled`.
* `radio.outdoor=en(d.outdoor_mode_override=="on" || (=="default" && setting[mgmt].outdoor_mode_enabled))`.

### 6.7 Per radio `radio.R.*`

| Key | Value / source |
|---|---|
| phyname | `r.name` |
| ack.auto / acktimeout | `config.ackauto.<mac>.<band>` / `config.acktimeout...` site properties; defaults `disabled` / `64` |
| ampdu.status=enabled, clksel=1, countrycode=<country>, cwm.enable=0 | constants |
| cwm.mode | `1` if chwidth≠20 **and** band ng, else `0` |
| forbiasauto=0 | constant |
| mode | `master` (`managed` if all VAPs on the radio are wds uplinks, or for an Element device) |
| rate.auto=enabled, rate.mcs=auto | constants |
| rfscan | `en(r.spectrum_enabled)`; false for normal radios |
| bcmc_l2_filter.status | `en(config.mcast_filter_enabled ?? true)` |
| bgscan.status=disabled | constant |
| antenna.gain | `r.antenna_gain ?? 6` |
| antenna | `r.antenna_id ?? -1` |
| txpower_mode | `r.tx_power_mode` (e.g. `auto`) |
| txpower | `r.tx_power ?? "auto"` |
| channel (ng/na) | `r.channel`; default is the band's default channel, which is `"0"` for ng/na |
| freq (6e only, instead of channel) | channel `auto`, or no PSC-only flag: 37. `auto` gives **`0`**. Otherwise the centerFrequency of the 20 MHz entry whose `subChannels` contains the channel, from the 6 GHz 20 MHz channel table (= 5950+5·ch). With the PSC-only flag (wifi_caps 2^30, set here), `auto` stays `auto` and becomes `freq=0` |
| ieee_mode | `"11n" + (ng?"g":"a") + "ht" + chwidth`, so 6E is also `11naht…` |
| acsdfs | supportsAcsDfs and band na: `en(setting[radio_ai].radios_configuration[radio=na].dfs)` |
| blklst | supportsAcsDfs and channel `auto`: comma-joined `setting[radio_ai].channels_blacklist` channels for this band. Order is a hash-set order **[inferred]**. Not emitted here: na has no blacklist entries, and ng is not auto |
| green_ap | if supportsGreenAp: `2` if `d.green_ap_enabled`, else `0` |
| hard_noisefloor.status | `disabled`, unless `setting[mgmt].advanced_feature_enabled` and the radio's sens_level is enabled (then max_sens/minrssi lines follow) |
| stamgr.R.* | only if advanced features and (`min_rssi_enabled` or `loadbalance_enabled`) |
| VAP list | for each VAP on this radio, in deploy order. If any VAP on the radio is `first_on_radio`, that VAP gets `radio.R.devname=<athdev>`, `radio.R.status`; every other VAP gets `radio.R.virtual.<vap_index_on_radio>.devname`, `.status`, `.mode=master` (`managed` for a wds uplink). Status is `disabled` if `tx_power_mode==disabled` |

chwidth is the minimum of three values:

* the widest width the country allows on this band;
* `r.ht`, or else for UAPs `setting[radio_ai].radios_configuration[band].channel_width`,
  or else the model default, or else the band default (ng 20, na 80, 6e 160);
* the hardware maximum: `has_eht320` gives 320, `has_eht240` 240, `has_ht160` 160, 11ac/ax
  80, otherwise 40.

A US 6E-high radio is further capped at 160. Here it equals `r.ht`: 20, 40 and 160.

### 6.8 Per VAP `aaa.N.*`, N = section_index

These are in emission order. `wpa3eff = w.wpa3_support || band==6e`.

| Key | Value / source |
|---|---|
| pmf.status / pmf.mode | `pmf_mode`: disabled→0, optional→1, required→2 (forced 0 for wds). Status is `en(mode≠0)` |
| ft.status | `en(w.fast_roaming_enabled)` after the per-radio transform |
| log_level | only if `w.log_level ≥ 0` |
| country_beacon | `en(w.country_beacon)` |
| 11k.status | `en(w.rrm_enabled)` |
| br.devname | name of the bridge whose ports contain the VAP (or its `mldK`); default `br0` |
| devname | athdev |
| driver | `madwifi` |
| ssid | `w.name` |
| status | `disabled` if `tx_power_mode==disabled` or wds uplink, else `enabled` |
| verbose | `2` (`4` when the controller is in debug mode) |
| wpa | wpa_mode: auto→3, wpa1→1, wpa2→2. WPA3 forces wpa2 |
| eapol_version | 1 for wpa1, else 2 |
| wpa.group_rekey | `0` for wds or Element WLANs, else `w.group_rekey ?? 3600` |
| p2p, p2p_cross_connect, proxy_arp, tdls_prohibit | `en(w.<field>)` |
| is_guest | `tf(w.is_guest)` |
| bss_transition | `en(w.bss_transition ?? true)` |
| id | `w.short_id` |
| wpa3.support=enabled, wpa3.transition=en(w.wpa3_transition) | only if wpa3eff |
| (EAP only) wpa3.enhanced_192, wpa.key.1.mgmt=WPA-EAP/OSEN, auth_cache, radius… | not used here |
| wpa3.ft.status | (SAE block) `en(transition ? w.wpa3_fast_roaming : w.fast_roaming_enabled)` |
| sae.anti_clogging / sae.sync | `w.sae_anti_clogging` / `w.sae_sync`, only if > 0 |
| sae.groups.K.group, sae.has_groups | from `w.sae_groups` |
| sae.psk.1.psk / sae.psk.1.mac | non-transition: the default SAE password (from the `sae_psk` list entry with mac ff:ff… or no mac/id; else `x_passphrase`) `<redacted>` and `ff:ff:ff:ff:ff:ff`. In transition mode a `wpa.psk=` line is written here instead, so `wpa.psk` appears twice |
| sae.psk.K.* , dynamic_vlan | from the `w.sae_psk` list (per-station passwords) |
| wpa.key.1.mgmt | `SAE` if wpa3eff, else `WPA-PSK` |
| wpa.psk | `w.x_passphrase ?? "letmeinnow"` `<redacted>` |
| wpa.psk_radius, PPSK lines | UID-IoT / `private_preshared_keys_enabled` only |
| wpa.1.pairwise | `wpa_enc`: auto gives `CCMP` (`TKIP CCMP` only for wpa1 non-WPA3); otherwise the upper-cased value (`CCMP`, `GCMP-256`…) |
| pmf.cipher | `pmf_cipher`: auto and aes-128-cmac give `AES-128-CMAC`; bip-gmac-256 gives `BIP-GMAC-256` |
| nas_identifier | RADIUS only |
| radius.macacl.status | `disabled`, unless `radius_mac_auth_enabled` (then emptypassword/format lines) |
| hide_ssid | `tf(w.hide_ssid)` |
| iapp_key | **written after the wireless block**: `w.x_iapp_key` if `iapp_enabled ?? true` and non-empty. The Element WLAN has none `<redacted>` |

Open, OWE and WEP WLANs use a shorter `aaa` block. Not used here.

### 6.9 Per VAP `wireless.N.*`

These are emitted after the `aaa` block of the same N, before `iapp_key`.

| Key | Value / source |
|---|---|
| mode | `master` (`managed` for a wds uplink) |
| devname | athdev |
| id | `short_id` |
| status | `disabled` iff `tx_power_mode==disabled` |
| authmode | `0` if open and not uplink, else `1` |
| l2_isolation | `en(w.l2_isolation ?? w.is_guest)` |
| is_guest | `tf(is_guest)` |
| security | `none` (WEP: `wep64` / `wep128` / `aes128`, plus key lines) |
| addmtikie | `disabled` |
| ssid, hide_ssid | name, `tf(hide_ssid)` |
| mac_acl.status=enabled, mac_acl.policy=deny, wmm=enabled | constants |
| uapsd | `en(w.uapsd_enabled)` |
| parent | radio phy (`wifiN`) |
| puren | `0` |
| pureg | `0` iff band ng **and** 802.11b support. 802.11b support means not wds, and the `minrate_ng_data_rate_kbps` group (default 1000) is in {1000,2000,5500,11000} or {6000,9000}. Otherwise `1`, so always `1` on 5/6 GHz |
| usage | `user` / `guest` (`uplink` / `downlink` for wds) |
| wds | `en(wds and not tethering)` |
| mcast.enhance | `1` if `mcastenhance_enabled`, else `0` |
| multicast.inspect | `tf(supportsMulticastInspect && !serviceWlan)`. A service WLAN is wds, Element, tethering, spectrum, or a name matching `vport-…`/`vwire-…`/`element-<16hex>`. So element gets `false` |
| autowds | `disabled` |
| vport | `en(wds uplink && not Element device)` (absent for tethering) |
| vwire | `en(is_wds_downlink)` |
| schedule_enabled | `en(schedule)`; schedule lines follow only if enabled |
| no2ghz_oui | `en(w.no2ghz_oui && band==ng && some deployed VAP on band na has the same name)` |
| element_adopt | `en(w.element_adopt)` |
| iot=enabled, qbssload=disabled | only if `w.enhanced_iot` |
| mld | `mld<k>` if supportsMlo and the WLAN has `mlo_enabled` + `mld_index` |
| advertise_ap_name | if supported: `en(w.advertise_device_name_in_beacon)` |
| multicast.suppressor, dgaf_disable | multicast suppressor / Hotspot 2.0 only |
| mcastrate | `config.mcast_rate.<mac>.<band>`, else `config.mcast_rate.wlan.<ssid>`, else `w.mcast_rate ?? "auto"` |
| mgmt_rate, bcast.enhance (property form) | only from those site properties |
| bga_filter | if wifi_caps 64: `en(!config.forward_bpdu && not wds)` |
| dtim_period | If `iot_dtim_lock` and ng: 3. If `dtim_mode=="custom"`: `dtim_ng`/`dtim_na`/`dtim_6e`. Default ng→**1**, others→**3** |
| minrate_data, beacon_rate, mgmt_rate, minrate_cck_rates.status, minrate_below_disable | **ng: always** written. **na: only if `minrate_na_enabled`. 6e: never.** For ng: rate = `minrate_ng_data_rate_kbps ?? 1000`; beacon=mgmt=rate, except 6000/9000→11000 and 18000/36000/48000/54000→24000; `cck = tf(rate ∈ {1000,2000,5500,11000,6000,9000})`; `minrate_below_disable=true` if `minrate_ng_advertising_rates`. For na: rate = `minrate_na_data_rate_kbps ?? 6000`, beacon = rate. `minrate_ng_enabled` is **not** consulted |
| bcfilt.* | only with a broadcast filter or aggressive multicast suppressor |
| btm_disassoc.status / threshold | If assisted roaming is supported, band na/6e, not wds/Element, and `roaming_assistant_{6e,na}_enabled`: `enabled` and `roaming_assistant_{6e,na}_rssi ?? -88 / -75`. Here only HomeNet6 on 6 GHz |
| dns_cache / dns_bypass | only if supported and `dns_assistance_mode≠off` |

### 6.10 `# mesh`, `# bandsteering`, `# stamgr`

* **mesh.** With supportMeshv3 (and not a UX-family device in a special env): `mesh.status`
  = enabled, `version=3`, `essid=setting[connectivity].x_mesh_essid`,
  `psk=x_mesh_psk` `<redacted>`. Then `mesh.serial1/2` if `d.mesh_uplink_1/2`. Without
  meshv3: `mesh.status=disabled`. This is written even though no mesh VAP exists.
* **bandsteering.** If supported: the header, then `bandsteering.status=disabled` unless
  `advanced_feature_enabled` and `d.bandsteering_mode ?? "off"` is not `off`.
* **stamgr.** `stamgr.status=disabled` unless a radio set the stamgr flag (min-RSSI or load
  balancing).

### 6.11 `# connectivity`

* If `supportVwire && setting[connectivity].enabled ?? true` and the device is not UniFi OS
  (or is in mesh):
  1. `connectivity.status=enabled`.
  2. `connectivity.uplink` (custom uplink type) or `connectivity.uplink_gateway`. The
     latter is written only if the management network is not the default LAN; it is the
     subnet address of that network.
  3. `uplink_wds` (`.K.devname` with multi-vport).
  4. `connectivity.uplink_eth=<first vlandev>`.
  5. `connectivity.uplink_bridge=br0` (or `br<mgmt vlan>` for UX).
* Otherwise `connectivity.status=disabled`.

### 6.12 `# vlan`

If vlandevs and vlansToDeploy are non-empty: `vlan.status=enabled`, then for each VLAN (in
HashSet order) and each vlandev (in order): `vlan.K.devname`, `vlan.K.id`, with K from 1.
Otherwise `vlan.status=disabled`. See [section 5](#5-bridges-vlans-and-the-odd-wifi0ap1101).

### 6.13 `# bridge`

* `bridge.status=enabled`.
* Per bridge, in creation order: `bridge.B.devname=<br_name>`, `fd=1`,
  `stp.status=disabled`. B comes from `config_meta.bridge_index`.
* Then per port, in stored order: `bridge.B.port.P.devname`. P comes from
  `config_meta.bridge_port`.

### 6.14 `# mark`

Written with supportQOSMarkBits. These are constants for a UAP:

| Entry | name | bits | shift | location |
|---|---|---|---|---|
| `mark.1` | guest | 2 | 30 | skb |
| `mark.2` | vapid | 5 | 11 | ubnt |
| `mark.3` | associd | 11 | 0 | ubnt |

### 6.15 `# qos`, `#bonding`

* `qos.status=disabled` unless the AP has a guest VAP with the guest portal enabled, or a
  rate-limited user group exists.
* `#bonding` / `bonding.status=disabled` unless native bonds or `config_network.bonding_enabled`
  apply. The header has no space.

### 6.16 `# netconf`

* `netconf.status=enabled`.
* Interface order:
  1. bridge interfaces (br0, br0.101) with `up=enabled`;
  2. ethernet (eth0) with `promisc=enabled`, `up=enabled`;
  3. one per VAP in deploy order, with `promisc=enabled` and `up`;
  4. VLAN interfaces (eth0.101, element2g.101) with `up=enabled`;
  5. `mldK` interfaces with `promisc=enabled`, `up=enabled`.
* For a VAP, `up` is `disabled` when the VAP will be brought up by hostapd: not a wds
  uplink, and (supportOpenHostapd or WPA2/WPA3). Otherwise `enabled`.
* Each entry is written as `netconf.N.status`, `devname`, `ip=0.0.0.0`
  (static IP only on the mgmt dev), `autoip.status=disabled`, `[netmask]`, `[promisc]`, `up`.
* `status` is `disabled` only if the device's runtime `vap_table` shows the VAP's radio with
  `tx_power_mode=disabled`.
* N comes from `config_meta.netconf`.

### 6.17 `# mac acl`

1. Lock-to-AP set: MACs of `user` documents with `fixed_ap_enabled`, a non-empty
   `fixed_ap_mac` that is **not this AP**, and whose target AP has `fixed_ap_available`.
   * The order is a hash-set order: bucket `(h^(h>>>16)) & 15`, where `h` is the Java
     `String.hashCode` of the MAC (more buckets past 12 entries), collisions in
     insertion order. This was confirmed against Downstairs's three-entry list.
   * A client locked to *this* AP is **not** listed. The ACL is a deny list of clients
     pinned elsewhere.
2. For each VAP in deploy order that has `mac_filter_enabled` or a non-empty set, emit
   `macacl.K.status=enabled`, `devname`, `acl.status=enabled`. Then `acl.policy`: the WLAN's
   `mac_filter_policy` if filtering is on, else `deny`.
3. Then the entries `acl.M.status=enabled`, `mac`, `type=lock2ap`; with a mac filter, user
   entries are merged (type `user`).
4. `macacl.status` is `enabled` if any VAP qualifies.

**Blocked clients** (`user.blocked=true`) are **not** in `system_cfg`. They go in the
separate setparam field `blocked_sta` (MACs joined by `\n`), which
the AP stores as `/etc/persistent/cfg/blocked_sta`.

### 6.18 `# dhcpc`, `# route`, `# resolv`

* **dhcpc.** `dhcpc.status=enabled`. If `config_network.type` is not `static`:
  `dhcpc.1.status=enabled` and `devname=br0`. Guest or mDNS bridges add `ip_only` entries.
* **route.** A static default `route.1.*` is written only for a static IP; then
  `route.status=enabled`.
* **resolv.** `resolv.status=enabled`, then `resolv.host.1.name`.
  * The name is `d.name` with trailing `+` → `-Plus` and inner `+` → `-Plus-`; then all
    characters except `[0-9A-Za-z-]` are removed, leading `-` is trimmed, and the result is
    cut to 31 characters. "U7 Upstairs" becomes `U7Upstairs`.
  * Nameservers: with DHCP, `resolv.nameserver.{1,2}.status=disabled`. With a static IP,
    `dns1`/`dns2`/`dnssuffix`.

### 6.19 `# ebtables`

The rules are built in this order:

1. mDNS chains, for the mDNS-SD bridge feature only.
2. Per wlan interface (keyed by mld devname or VAP name, first wins):
   * BGA drop rules, only when wifi_caps 64 is missing.
   * The 802.1X uplink rule (wds uplink).
   * Guest chains.
   * `-t broute -A BROUTING -i <if> -p 802_1Q -j DROP` if the VAP is VLAN-tagged or guest.
3. Per VLAN in HashSet order: `-t broute -A BROUTING --vlan-id <v> -p 802_1Q -j DROP`.
4. The guest table, only if a guest VAP exists.

If the list is empty and QoS is off, the output is `ebtables.status=disabled`. Otherwise it
is `ebtables.status=enabled`, `ebtables.add_vlan.status=disabled`, then
`ebtables.K.cmd=<rule>`.

### 6.20 `# iptables`, `# redirector`, `# ipset`, `# dnsmasq`

All four are `disabled` unless the guest portal is active on a guest VAP (or mDNS proxy
custom mode for iptables).

* `iptables.status=disabled` and `ip6tables.status=disabled`.
* `redirector.status=disabled`.
* `ipset.status=disabled`, unless supportIPSet and a guest VAP exists.
* `dnsmasq.status=disabled`.

### 6.21 `# syslog`

* `setting[rsyslogd]` here has `enabled`, `this_controller`,
  `this_controller_encrypted_only` and `log_all_contents`. With encryption supported:
  * `syslog.status=enabled`.
  * `syslog.level`: `8` if `rsyslogd.debug`; `5` if logging to this controller and the
    controller's remote-log directory is on RAMDISK; else **`7`**.
  * `syslog.remote.encrypt=enabled`, `syslog.remote.key=d.syslog_key` `<redacted>`.
  * `syslog.remote.ip` = `d.inform_ip`, falling back to the controller's address for
    `d.ip`. `syslog.remote.port=5514`, `syslog.remote.status=enabled`.
  * `netconsole.host` = the same IP, `netconsole.port=5514`, `netconsole.status=enabled`.
* For an external server: `rsyslogd.ip/port`, and `netconsole_*` if `netconsole_enabled`.
* If the server is encrypted-only and the device cannot encrypt, the section is omitted.

### 6.22 `# sshd`

* If `setting[mgmt].x_ssh_enabled ?? true`:
  * `sshd.status=enabled`, `sshd.auth.passwd=en(x_ssh_auth_password_enabled ?? true)`.
  * Per `x_ssh_keys` entry K: `sshd.auth.key.K.{status,value,type,comment}`.
  * Unless `x_ssh_bind_wildcard`: `sshd.1.status=enabled` and `sshd.1.ifname=br0`.
* Otherwise `sshd.status=disabled`, `sshd.1.status=enabled`, `sshd.1.ifname=lo`.

### 6.23 `# ntpclient`

`setting[ntp].ntp_server_1..4` entries that are valid IPv4 addresses or hostnames are kept.
If any remain: `ntpclient.status=enabled`, then `ntpclient.K.status=enabled` and
`server=<s>`. Otherwise `ntpclient.status=disabled`.

### 6.24 `# switch`

Written with fw_caps 16:

* `switch.status` and `switch.vlan.status` are `en(d.switch_vlan_enabled)`; the
  force-enable model requirement does not apply here, so both are `disabled`.
* `switch.jumboframes=en(d.jumboframe_enabled)`.
* `switch.dot1x.status=disabled`.
* Per port, for 1..`ethernet_table[0].num_port` (1 here): `switch.port.P.name`, from the
  `port_overrides` name or `Port P`, and `switch.port.P.opmode=switch`.
* autoneg, flowctrl, egress and PVID lines appear only when configured.

### 6.25 `# pathmon`

Constants: `status=enabled`, `interval=5`, `timeout=1000`, `ema_samples=60`, `size=56`,
`target.1.type=gateway`, `target.2.type=uplink`.

### 6.26 `# cron`

The section is written only if a job exists. Then `cron.status=enabled` and `cron.1.status=enabled`,
`user=<ssh username>`. The jobs, numbered `cron.1.job.K` in this order:

| Job | Condition | schedule | cmd |
|---|---|---|---|
| WLAN schedule | any VAP schedule | `1-59/5 * * * *` | `syswrapper.sh schedule-action` |
| Walled garden | walled garden without ipset | `*/10 * * * *` | `syswrapper.sh refresh-walled-garden 1` |
| DFS reset | a DFS-capable na radio on a fixed DFS channel | `0 2 * * *` | `syswrapper.sh dfs-reset` |
| 11k scan | **any deployed VAP has `fast_roaming_enabled`** | `0 4 * * *` | `syswrapper.sh 11k-scan` |

### 6.27 `# DPI Fingerprint`, `# misc`

* `# DPI Fingerprint` is the header only; `dpi.ip`/`dpi.port` are written only when the
  site gateway is UniFi OS.
* `# misc` is then followed by any `config.system_cfg.*` property lines.

## 7. Features not used here, and what enables them

Each of these is not emitted, or emitted only as `disabled`, while the condition is off.

* **Guest portal / hotspot.** Turned on by a WLAN with `is_guest` plus
  `setting[guest_access].portal_enabled`. It adds `qos.*`, guest ebtables chains,
  `iptables` redirects, `redirector.*`, `ipset.*`, `dnsmasq.*`, `dhcpc.K.ip_only`, and the
  walled garden.
* **WPA-Enterprise / RADIUS MAC auth / OSEN / Hotspot 2.0.** Turned on by `security=wpaeap`,
  `radius_mac_auth_enabled`, or `hotspot2conf_enabled`. Adds RADIUS servers from
  `radiusprofile`, `nas_identifier`, `filter_id`, and hs20 lines.
* **WEP, open, OWE.** By `security`; OWE transition adds a hidden supplementary VAP with
  meta `flags=1`.
* **PPSK / sae_psk lists.** By `private_preshared_keys_enabled` or `sae_psk`.
* **MAC filter.** By `mac_filter_enabled`; adds `user` ACL entries and the allow/deny policy.
* **Mesh / wireless uplink.** By `radio_table[].vwire_enabled` or `vwire_table` (vwire
  downlink VAPs), or a device in mesh mode (vport uplink); `connectivity.uplink_wds`.
* **Band steering.** By `d.bandsteering_mode != off` plus advanced features.
  **Airtime fairness** needs wifi_caps 32 (absent).
* **Min-RSSI / load balancing.** By radio `min_rssi_enabled` / `loadbalance_enabled` plus
  advanced features; gives `stamgr.R.*` and `stamgr.interval`.
* **Hard noise floor.** By radio `sens_level_enabled` / `hard_noise_floor_enabled`.
* **Schedules.** By `schedule_with_duration`; gives `wireless.N.schedule_*` and the cron job.
* **Management VLAN.** By `d.mgmt_network_id` set to a network whose VLAN differs from the
  default LAN. Changes the mgmt bridge to tagged ports and renames uplinks.
* **Static IP.** By `d.config_network.type=static`; adds `netconf` ip/netmask, `route.1`,
  `resolv.nameserver`, and drops `dhcpc.1`.
* **SNMP.** By `setting[snmp].enabled`. **Baresip / LTE / LCM / RPS / outlets.** By hardware.
* **AFC, low-performance mode, outdoor mode, green AP.** By
  `d.afc_enabled` (in a supported country), wifi_caps 2^26, `outdoor_mode_override` or
  `setting[mgmt].outdoor_mode_enabled`, and `d.green_ap_enabled`.
* **mDNS proxy (custom), DNS assistance, multicast suppressor, broadcast filter, multicast
  enhancement.** By the corresponding WLAN fields.
* **Bonding.** By `config_network.bonding_enabled` on two-port models.
* **Element.** Turned on by `setting[element_adopt].enabled`, and it **is on**. The
  `# element` section is only for Element *devices*. On a UAP the effect
  is the extra Element WLAN on every radio plus the 2.4 GHz VLAN trunking described in
  [section 5](#5-bridges-vlans-and-the-odd-wifi0ap1101).

## 8. Inputs read, by collection

* **device** (the AP itself): `site_id`, `mac`, `serial`, `name`, `radio_table[]` (name,
  radio, channel, ht, tx_power_mode, tx_power, antenna_gain, antenna_id, has_*, is_11*,
  radio_caps2, vwire_enabled), `led_override*`, `outdoor_mode_override`,
  `config_network`, `mgmt_network_id`, `inform_ip`/`ip`, `syslog_key`, `ethernet_table`,
  `has_eth1`, the caps fields, `bandsteering_mode`, `green_ap_enabled`, `jumboframe_enabled`,
  `fixed_ap_available` (the other AP's, for lock2ap), `x_vwirekey`/`vwire_table` (mesh).
  The runtime `vap_table` (from the AP's informs) affects only `netconf.N.status`.
* **wlanconf**: everything in §6.8 and §6.9, plus `enabled`, `ap_group_ids`, `wlan_bands`,
  `networkconf_id`, `attr_hidden_id`, `short_id`.
* **networkconf**: `vlan_enabled`, `vlan`, `_id`, and the default LAN.
* **setting**: `mgmt`, `super_mgmt`, `locale`, `country`, `connectivity`,
  `element_adopt`, `guest_access`, `rsyslogd`, `ntp`, `radio_ai`, `snmp`, `baresip`.
* **site**: `anonymous_id`.
* **user**: `fixed_ap_*` (lock2ap), and `blocked` (blocked_sta only).
* **usergroup**: rate limits (QoS only).
* **apgroup**: membership.
* **radiusprofile**: EAP only.
* **config_meta**: the indexes (see [section 3](#3-index-allocation-config_meta)).
* **Controller-level values not in the database**: version, `reporter-uuid`, debug flag,
  and whether the remote log directory is on RAMDISK. Site `config.properties` overrides
  (`config.*`) also live outside the database.

## 9. Order details a re-implementation must copy

Order matters for an exact byte match (the AP probably does not care).

* Per-VAP sections (`aaa`/`wireless`, `macacl`, VAP netconf) are in **deploy order**
  (radio-major, then WLAN natural order, then Element), not section-index order.
* `radio.R.devname` (the first VAP) is written where that VAP falls in deploy order, among
  the `virtual.K` lines.
* `aaa.N.iapp_key` comes **after** the `wireless.N.*` block.
* Hash-set orders: lock2ap MACs, VLAN ids, `blklst` channels.

## 10. `cfgversion`, `mgmt_cfg`, `blocked_sta`

* **`cfgversion` is not a hash.** It is **16 random lowercase hex characters**. The UniFi
  controller generated a new one at adoption, whenever a config change triggered
  re-provisioning, and (with provision-on-startup) for every device when it started.
  ap-coordinator-lite does the same: a new random cfgversion whenever the generated
  config changes.

  The AP echoes the cfgversion in each inform. A mismatch makes the controller answer the
  inform with a `setparam` containing:
  * `cfgversion`;
  * `cfgtimeout=300`, only if "test and commit" is supported and enabled;
  * `system_cfg`;
  * `blocked_sta`, if supported;
  * `mgmt_cfg`.
* **Skip optimisation.** Per device, keep a checksum of
  `system_cfg + blocked_sta + mgmt_cfg-with-cfgversion-lines-removed` together with the
  payload's cfgversion. If the device reports a different cfgversion but the checksum is
  unchanged, skip provisioning and adopt the device's cfgversion. ap-coordinator-lite
  keeps a SHA-256 content hash for this (`controller.ContentHash`).
* **`mgmt_cfg`** is short. Lines, in order:
  1. `capability=notif,notif-assoc-stat` (switches add `fastapply-bg`);
  2. `selfrun_guest_mode=pass|off`;
  3. `cfgversion=<16 hex>`;
  4. `led_enabled=true|false`;
  5. `stun_url=stun://<inform host>/`;
  6. `mgmt_url=https://<host>:8443/manage/site/<site name>`;
  7. `authkey=<x_authkey>`, only if the device informed with a different key;
  8. `inform_url=…`, only when it must change;
  9. `use_aes_gcm=true`;
  10. `report_crash=true`.

  The AP stores these as `mgmt.*` in `/etc/persistent/cfg/mgmt`, together with its own
  `mgmt.is_default`, `cfgversion_effective/_saved`, `servers.1.url` and so on. The inform
  and setparam flow itself is documented in [protocol.md](protocol.md).

## 11. Verification

Verification was done privately, against data that is not published: the settings
exported from the UniFi controller that managed two U7 Pro Max APs, and the
`/tmp/system.cfg` each AP was running. The generator (first a throwaway prototype, then
`internal/cfggen`) was run on the imported settings and its output diffed with the real
files. It covers only the branches that site reaches; anything else returns
`ErrUnsupported`.

* Result:
  * Upstairs: 1000/1000 lines, **identical including order**.
  * Downstairs: 1052/1052 lines, **identical including order**.
  * **Unexplained lines: none.**

The public test suite cannot use those files (they contain the site's secrets). Instead,
`internal/cfggen/cfggen_test.go` imports `internal/demo/site`, the same controller export
with every identifier, name and secret replaced and a small synthetic client list (one
client blocked, one locked to an AP), and compares the output with golden files in
`internal/cfggen/testdata/golden`. Apart from the values and the lock-to-AP (`macacl`)
sections that depend on the client list, the golden files have the same lines in the same
order as the real APs' files. They guard against regressions; `go test ./internal/cfggen
-update` rewrites them after an intended change. `TestReproducesOwnAP` compares against
your own APs' files if you put them in the gitignored `research/private/`.

Some values are model constants or controller-level values that cannot be derived from the
controller's database:

* the capability flags marked [inferred] in [section 2](#2-device-capability-bits-that-matter);
* the controller version and `reporter-uuid`;
* `syslog.level` 7 (non-RAMDISK).

The table below normalises every index to `N`; each row covers every real line of that
pattern. "Upstairs" and "Downstairs" are line counts in each AP's file.

| Section | Key pattern | Upstairs | Downstairs | Reproduced |
|---|---|---|---|---|
| `# unifi` | `# unifi` | 1 | 1 | yes |
| `# unifi` | `unifi.version` | 1 | 1 | yes |
| `# unifi` | `unifi.anonymous_controller_id` | 1 | 1 | yes |
| `# unifi` | `unifi.anonymous_site_id` | 1 | 1 | yes |
| `# unifi` | `unifi.reporterid` | 1 | 1 | yes |
| `# unifi` | `unifi.siteid` | 1 | 1 | yes |
| `# unifi` | `unifi.idp` | 1 | 1 | yes |
| `# unifi` | `unifi.mcip` | 1 | 1 | yes |
| `# unifi` | `unifi.key` | 1 | 1 | yes |
| `# unifi` | `unifi.feature.always_send_crash_logs` | 1 | 1 | yes |
| `# unifi` | `unifi.cfgcap_info` | 1 | 1 | yes |
| `# system` | `# system` | 1 | 1 | yes |
| `# system` | `system.analytics.status` | 1 | 1 | yes |
| `# system` | `system.timezone` | 1 | 1 | yes |
| `# system` | `locale.timezone` | 1 | 1 | yes |
| `# users` | `# users` | 1 | 1 | yes |
| `# users` | `users.status` | 1 | 1 | yes |
| `# users` | `users.N.name` | 2 | 2 | yes |
| `# users` | `users.N.password` | 2 | 2 | yes |
| `# users` | `users.N.status` | 2 | 2 | yes |
| `# users` | `users.N.shell` | 1 | 1 | yes |
| `# users` | `ledbar.status` | 1 | 1 | yes |
| `# users` | `ledbar.persistent` | 1 | 1 | yes |
| `# users` | `ledbar.brightness` | 1 | 0 | yes |
| `# users` | `ledbar.active` | 1 | 0 | yes |
| `# mlo` | `# mlo` | 1 | 1 | yes |
| `# mlo` | `mlo.status` | 1 | 1 | yes |
| `# mlo` | `mlo.N.devname` | 1 | 1 | yes |
| `# mlo` | `mlo.N.mode` | 1 | 1 | yes |
| `# wlans (radio)` | `# wlans (radio)` | 1 | 1 | yes |
| `# wlans (radio)` | `radio.status` | 1 | 1 | yes |
| `# wlans (radio)` | `radio.countrycode` | 1 | 1 | yes |
| `# wlans (radio)` | `aaa.status` | 1 | 1 | yes |
| `# wlans (radio)` | `wireless.status` | 1 | 1 | yes |
| `# wlans (radio)` | `radio.outdoor` | 1 | 1 | yes |
| `# wlans (radio)` | `radio.N.phyname` | 3 | 3 | yes |
| `# wlans (radio)` | `radio.N.ack.auto` | 3 | 3 | yes |
| `# wlans (radio)` | `radio.N.acktimeout` | 3 | 3 | yes |
| `# wlans (radio)` | `radio.N.ampdu.status` | 3 | 3 | yes |
| `# wlans (radio)` | `radio.N.clksel` | 3 | 3 | yes |
| `# wlans (radio)` | `radio.N.countrycode` | 3 | 3 | yes |
| `# wlans (radio)` | `radio.N.cwm.enable` | 3 | 3 | yes |
| `# wlans (radio)` | `radio.N.cwm.mode` | 3 | 3 | yes |
| `# wlans (radio)` | `radio.N.forbiasauto` | 3 | 3 | yes |
| `# wlans (radio)` | `radio.N.mode` | 3 | 3 | yes |
| `# wlans (radio)` | `radio.N.rate.auto` | 3 | 3 | yes |
| `# wlans (radio)` | `radio.N.rate.mcs` | 3 | 3 | yes |
| `# wlans (radio)` | `radio.N.rfscan` | 3 | 3 | yes |
| `# wlans (radio)` | `radio.N.bcmc_l2_filter.status` | 3 | 3 | yes |
| `# wlans (radio)` | `radio.N.bgscan.status` | 3 | 3 | yes |
| `# wlans (radio)` | `radio.N.antenna.gain` | 3 | 3 | yes |
| `# wlans (radio)` | `radio.N.antenna` | 3 | 3 | yes |
| `# wlans (radio)` | `radio.N.txpower_mode` | 3 | 3 | yes |
| `# wlans (radio)` | `radio.N.txpower` | 3 | 3 | yes |
| `# wlans (radio)` | `radio.N.channel` | 2 | 2 | yes |
| `# wlans (radio)` | `radio.N.freq` | 1 | 1 | yes |
| `# wlans (radio)` | `radio.N.ieee_mode` | 3 | 3 | yes |
| `# wlans (radio)` | `radio.N.acsdfs` | 1 | 1 | yes |
| `# wlans (radio)` | `radio.N.green_ap` | 3 | 3 | yes |
| `# wlans (radio)` | `radio.N.hard_noisefloor.status` | 3 | 3 | yes |
| `# wlans (radio)` | `radio.N.devname` | 3 | 3 | yes |
| `# wlans (radio)` | `radio.N.status` | 3 | 3 | yes |
| `# wlans (radio)` | `radio.N.virtual.N.devname` | 6 | 6 | yes |
| `# wlans (radio)` | `radio.N.virtual.N.status` | 6 | 6 | yes |
| `# wlans (radio)` | `radio.N.virtual.N.mode` | 6 | 6 | yes |
| `# wlans (radio)` | `aaa.N.pmf.status` | 9 | 9 | yes |
| `# wlans (radio)` | `aaa.N.pmf.mode` | 9 | 9 | yes |
| `# wlans (radio)` | `aaa.N.ft.status` | 9 | 9 | yes |
| `# wlans (radio)` | `aaa.N.country_beacon` | 9 | 9 | yes |
| `# wlans (radio)` | `aaa.N.11k.status` | 9 | 9 | yes |
| `# wlans (radio)` | `aaa.N.br.devname` | 9 | 9 | yes |
| `# wlans (radio)` | `aaa.N.devname` | 9 | 9 | yes |
| `# wlans (radio)` | `aaa.N.driver` | 9 | 9 | yes |
| `# wlans (radio)` | `aaa.N.ssid` | 9 | 9 | yes |
| `# wlans (radio)` | `aaa.N.status` | 9 | 9 | yes |
| `# wlans (radio)` | `aaa.N.verbose` | 9 | 9 | yes |
| `# wlans (radio)` | `aaa.N.wpa` | 9 | 9 | yes |
| `# wlans (radio)` | `aaa.N.eapol_version` | 9 | 9 | yes |
| `# wlans (radio)` | `aaa.N.wpa.group_rekey` | 9 | 9 | yes |
| `# wlans (radio)` | `aaa.N.p2p` | 9 | 9 | yes |
| `# wlans (radio)` | `aaa.N.p2p_cross_connect` | 9 | 9 | yes |
| `# wlans (radio)` | `aaa.N.proxy_arp` | 9 | 9 | yes |
| `# wlans (radio)` | `aaa.N.is_guest` | 9 | 9 | yes |
| `# wlans (radio)` | `aaa.N.tdls_prohibit` | 9 | 9 | yes |
| `# wlans (radio)` | `aaa.N.bss_transition` | 9 | 9 | yes |
| `# wlans (radio)` | `aaa.N.id` | 9 | 9 | yes |
| `# wlans (radio)` | `aaa.N.wpa3.support` | 4 | 4 | yes |
| `# wlans (radio)` | `aaa.N.wpa3.transition` | 4 | 4 | yes |
| `# wlans (radio)` | `aaa.N.wpa3.ft.status` | 4 | 4 | yes |
| `# wlans (radio)` | `aaa.N.sae.anti_clogging` | 3 | 3 | yes |
| `# wlans (radio)` | `aaa.N.sae.sync` | 3 | 3 | yes |
| `# wlans (radio)` | `aaa.N.sae.psk.N.psk` | 4 | 4 | yes |
| `# wlans (radio)` | `aaa.N.sae.psk.N.mac` | 4 | 4 | yes |
| `# wlans (radio)` | `aaa.N.wpa.key.N.mgmt` | 9 | 9 | yes |
| `# wlans (radio)` | `aaa.N.wpa.psk` | 9 | 9 | yes |
| `# wlans (radio)` | `aaa.N.wpa.N.pairwise` | 9 | 9 | yes |
| `# wlans (radio)` | `aaa.N.pmf.cipher` | 9 | 9 | yes |
| `# wlans (radio)` | `aaa.N.radius.macacl.status` | 9 | 9 | yes |
| `# wlans (radio)` | `aaa.N.hide_ssid` | 9 | 9 | yes |
| `# wlans (radio)` | `aaa.N.iapp_key` | 6 | 6 | yes |
| `# wlans (radio)` | `wireless.N.mode` | 9 | 9 | yes |
| `# wlans (radio)` | `wireless.N.devname` | 9 | 9 | yes |
| `# wlans (radio)` | `wireless.N.id` | 9 | 9 | yes |
| `# wlans (radio)` | `wireless.N.status` | 9 | 9 | yes |
| `# wlans (radio)` | `wireless.N.authmode` | 9 | 9 | yes |
| `# wlans (radio)` | `wireless.N.l2_isolation` | 9 | 9 | yes |
| `# wlans (radio)` | `wireless.N.is_guest` | 9 | 9 | yes |
| `# wlans (radio)` | `wireless.N.security` | 9 | 9 | yes |
| `# wlans (radio)` | `wireless.N.addmtikie` | 9 | 9 | yes |
| `# wlans (radio)` | `wireless.N.ssid` | 9 | 9 | yes |
| `# wlans (radio)` | `wireless.N.hide_ssid` | 9 | 9 | yes |
| `# wlans (radio)` | `wireless.N.mac_acl.status` | 9 | 9 | yes |
| `# wlans (radio)` | `wireless.N.mac_acl.policy` | 9 | 9 | yes |
| `# wlans (radio)` | `wireless.N.wmm` | 9 | 9 | yes |
| `# wlans (radio)` | `wireless.N.uapsd` | 9 | 9 | yes |
| `# wlans (radio)` | `wireless.N.parent` | 9 | 9 | yes |
| `# wlans (radio)` | `wireless.N.puren` | 9 | 9 | yes |
| `# wlans (radio)` | `wireless.N.pureg` | 9 | 9 | yes |
| `# wlans (radio)` | `wireless.N.usage` | 9 | 9 | yes |
| `# wlans (radio)` | `wireless.N.wds` | 9 | 9 | yes |
| `# wlans (radio)` | `wireless.N.mcast.enhance` | 9 | 9 | yes |
| `# wlans (radio)` | `wireless.N.multicast.inspect` | 9 | 9 | yes |
| `# wlans (radio)` | `wireless.N.autowds` | 9 | 9 | yes |
| `# wlans (radio)` | `wireless.N.vport` | 9 | 9 | yes |
| `# wlans (radio)` | `wireless.N.vwire` | 9 | 9 | yes |
| `# wlans (radio)` | `wireless.N.schedule_enabled` | 9 | 9 | yes |
| `# wlans (radio)` | `wireless.N.no2ghz_oui` | 9 | 9 | yes |
| `# wlans (radio)` | `wireless.N.element_adopt` | 9 | 9 | yes |
| `# wlans (radio)` | `wireless.N.iot` | 1 | 1 | yes |
| `# wlans (radio)` | `wireless.N.qbssload` | 1 | 1 | yes |
| `# wlans (radio)` | `wireless.N.mld` | 3 | 3 | yes |
| `# wlans (radio)` | `wireless.N.advertise_ap_name` | 9 | 9 | yes |
| `# wlans (radio)` | `wireless.N.mcastrate` | 9 | 9 | yes |
| `# wlans (radio)` | `wireless.N.bga_filter` | 9 | 9 | yes |
| `# wlans (radio)` | `wireless.N.dtim_period` | 9 | 9 | yes |
| `# wlans (radio)` | `wireless.N.minrate_data` | 4 | 4 | yes |
| `# wlans (radio)` | `wireless.N.beacon_rate` | 4 | 4 | yes |
| `# wlans (radio)` | `wireless.N.mgmt_rate` | 4 | 4 | yes |
| `# wlans (radio)` | `wireless.N.minrate_cck_rates.status` | 4 | 4 | yes |
| `# wlans (radio)` | `wireless.N.btm_disassoc.status` | 1 | 1 | yes |
| `# wlans (radio)` | `wireless.N.btm_disassoc.threshold` | 1 | 1 | yes |
| `# mesh` | `# mesh` | 1 | 1 | yes |
| `# mesh` | `mesh.status` | 1 | 1 | yes |
| `# mesh` | `mesh.version` | 1 | 1 | yes |
| `# mesh` | `mesh.essid` | 1 | 1 | yes |
| `# mesh` | `mesh.psk` | 1 | 1 | yes |
| `# bandsteering` | `# bandsteering` | 1 | 1 | yes |
| `# bandsteering` | `bandsteering.status` | 1 | 1 | yes |
| `# stamgr` | `# stamgr` | 1 | 1 | yes |
| `# stamgr` | `stamgr.status` | 1 | 1 | yes |
| `# connectivity` | `# connectivity` | 1 | 1 | yes |
| `# connectivity` | `connectivity.status` | 1 | 1 | yes |
| `# connectivity` | `connectivity.uplink_eth` | 1 | 1 | yes |
| `# connectivity` | `connectivity.uplink_bridge` | 1 | 1 | yes |
| `# vlan` | `# vlan` | 1 | 1 | yes |
| `# vlan` | `vlan.status` | 1 | 1 | yes |
| `# vlan` | `vlan.N.devname` | 2 | 2 | yes |
| `# vlan` | `vlan.N.id` | 2 | 2 | yes |
| `# bridge` | `# bridge` | 1 | 1 | yes |
| `# bridge` | `bridge.status` | 1 | 1 | yes |
| `# bridge` | `bridge.N.devname` | 2 | 2 | yes |
| `# bridge` | `bridge.N.fd` | 2 | 2 | yes |
| `# bridge` | `bridge.N.stp.status` | 2 | 2 | yes |
| `# bridge` | `bridge.N.port.N.devname` | 10 | 10 | yes |
| `# mark` | `# mark` | 1 | 1 | yes |
| `# mark` | `mark.N.name` | 3 | 3 | yes |
| `# mark` | `mark.N.bits` | 3 | 3 | yes |
| `# mark` | `mark.N.shift` | 3 | 3 | yes |
| `# mark` | `mark.N.location` | 3 | 3 | yes |
| `# qos` | `# qos` | 1 | 1 | yes |
| `# qos` | `qos.status` | 1 | 1 | yes |
| `#bonding` | `#bonding` | 1 | 1 | yes |
| `#bonding` | `bonding.status` | 1 | 1 | yes |
| `# netconf` | `# netconf` | 1 | 1 | yes |
| `# netconf` | `netconf.status` | 1 | 1 | yes |
| `# netconf` | `netconf.N.status` | 15 | 15 | yes |
| `# netconf` | `netconf.N.devname` | 15 | 15 | yes |
| `# netconf` | `netconf.N.ip` | 15 | 15 | yes |
| `# netconf` | `netconf.N.autoip.status` | 15 | 15 | yes |
| `# netconf` | `netconf.N.promisc` | 11 | 11 | yes |
| `# netconf` | `netconf.N.up` | 15 | 15 | yes |
| `# mac acl` | `# mac acl` | 1 | 1 | yes |
| `# mac acl` | `macacl.status` | 1 | 1 | yes |
| `# mac acl` | `macacl.N.status` | 9 | 9 | yes |
| `# mac acl` | `macacl.N.devname` | 9 | 9 | yes |
| `# mac acl` | `macacl.N.acl.status` | 9 | 9 | yes |
| `# mac acl` | `macacl.N.acl.policy` | 9 | 9 | yes |
| `# mac acl` | `macacl.N.acl.N.status` | 9 | 27 | yes |
| `# mac acl` | `macacl.N.acl.N.mac` | 9 | 27 | yes |
| `# mac acl` | `macacl.N.acl.N.type` | 9 | 27 | yes |
| `# dhcpc` | `# dhcpc` | 1 | 1 | yes |
| `# dhcpc` | `dhcpc.status` | 1 | 1 | yes |
| `# dhcpc` | `dhcpc.N.status` | 1 | 1 | yes |
| `# dhcpc` | `dhcpc.N.devname` | 1 | 1 | yes |
| `# route` | `# route` | 1 | 1 | yes |
| `# route` | `route.status` | 1 | 1 | yes |
| `# resolv` | `# resolv` | 1 | 1 | yes |
| `# resolv` | `resolv.status` | 1 | 1 | yes |
| `# resolv` | `resolv.host.N.name` | 1 | 1 | yes |
| `# resolv` | `resolv.nameserver.N.status` | 2 | 2 | yes |
| `# ebtables` | `# ebtables` | 1 | 1 | yes |
| `# ebtables` | `ebtables.status` | 1 | 1 | yes |
| `# ebtables` | `ebtables.add_vlan.status` | 1 | 1 | yes |
| `# ebtables` | `ebtables.N.cmd` | 2 | 2 | yes |
| `# iptables` | `# iptables` | 1 | 1 | yes |
| `# iptables` | `iptables.status` | 1 | 1 | yes |
| `# iptables` | `ip6tables.status` | 1 | 1 | yes |
| `# redirector` | `# redirector` | 1 | 1 | yes |
| `# redirector` | `redirector.status` | 1 | 1 | yes |
| `# ipset` | `# ipset` | 1 | 1 | yes |
| `# ipset` | `ipset.status` | 1 | 1 | yes |
| `# dnsmasq` | `# dnsmasq` | 1 | 1 | yes |
| `# dnsmasq` | `dnsmasq.status` | 1 | 1 | yes |
| `# syslog` | `# syslog` | 1 | 1 | yes |
| `# syslog` | `syslog.status` | 1 | 1 | yes |
| `# syslog` | `syslog.level` | 1 | 1 | yes |
| `# syslog` | `syslog.remote.encrypt` | 1 | 1 | yes |
| `# syslog` | `syslog.remote.key` | 1 | 1 | yes |
| `# syslog` | `syslog.remote.ip` | 1 | 1 | yes |
| `# syslog` | `syslog.remote.port` | 1 | 1 | yes |
| `# syslog` | `syslog.remote.status` | 1 | 1 | yes |
| `# syslog` | `netconsole.host` | 1 | 1 | yes |
| `# syslog` | `netconsole.port` | 1 | 1 | yes |
| `# syslog` | `netconsole.status` | 1 | 1 | yes |
| `# sshd` | `# sshd` | 1 | 1 | yes |
| `# sshd` | `sshd.status` | 1 | 1 | yes |
| `# sshd` | `sshd.auth.passwd` | 1 | 1 | yes |
| `# sshd` | `sshd.N.status` | 1 | 1 | yes |
| `# sshd` | `sshd.N.ifname` | 1 | 1 | yes |
| `# ntpclient` | `# ntpclient` | 1 | 1 | yes |
| `# ntpclient` | `ntpclient.status` | 1 | 1 | yes |
| `# ntpclient` | `ntpclient.N.status` | 4 | 4 | yes |
| `# ntpclient` | `ntpclient.N.server` | 4 | 4 | yes |
| `# switch` | `# switch` | 1 | 1 | yes |
| `# switch` | `switch.status` | 1 | 1 | yes |
| `# switch` | `switch.vlan.status` | 1 | 1 | yes |
| `# switch` | `switch.jumboframes` | 1 | 1 | yes |
| `# switch` | `switch.dot1x.status` | 1 | 1 | yes |
| `# switch` | `switch.port.N.name` | 1 | 1 | yes |
| `# switch` | `switch.port.N.opmode` | 1 | 1 | yes |
| `# pathmon` | `# pathmon` | 1 | 1 | yes |
| `# pathmon` | `pathmon.status` | 1 | 1 | yes |
| `# pathmon` | `pathmon.interval` | 1 | 1 | yes |
| `# pathmon` | `pathmon.timeout` | 1 | 1 | yes |
| `# pathmon` | `pathmon.ema_samples` | 1 | 1 | yes |
| `# pathmon` | `pathmon.size` | 1 | 1 | yes |
| `# pathmon` | `pathmon.target.N.type` | 2 | 2 | yes |
| `# cron` | `# cron` | 1 | 1 | yes |
| `# cron` | `cron.status` | 1 | 1 | yes |
| `# cron` | `cron.N.status` | 1 | 1 | yes |
| `# cron` | `cron.N.user` | 1 | 1 | yes |
| `# cron` | `cron.N.job.N.status` | 1 | 1 | yes |
| `# cron` | `cron.N.job.N.schedule` | 1 | 1 | yes |
| `# cron` | `cron.N.job.N.cmd` | 1 | 1 | yes |
| `# DPI Fingerprint` | `# DPI Fingerprint` | 1 | 1 | yes |
| `# misc` | `# misc` | 1 | 1 | yes |

Totals: Upstairs 1000 lines, Downstairs 1052 lines, all reproduced, and in the same order.

### Open questions and risks

1. **Fresh allocation and history.** When ap-coordinator-lite adds a WLAN, it applies the
   allocation rules in [section 3](#3-index-allocation-config_meta). Downstairs's exact
   history (6 GHz VAPs at ap7/ap8) is not reconstructible, but that is not needed: its
   imported table is kept.
2. **WLAN order.** The order comes from the old controller's database natural order
   **[inferred]**. For WLANs created in ap-coordinator-lite, creation order is used.
   Re-ordering only changes line order and new allocations.
3. **Untested branches.** These rules have not been exercised by any real file:
   transition-mode WPA3 (where `wpa.psk` is emitted twice), multiple VLANs (hash-set
   order), `blklst`, and the management VLAN. cfggen rejects some of them (the management
   VLAN, channel blacklists) as unsupported.
4. **6 GHz PMF.** The element WLAN on 6 GHz gets `pmf.status=disabled` with SAE. Whether
   the firmware silently upgrades this is unchecked.
5. **Controller-level constants.** `unifi.version` and `anonymous_controller_id` would
   normally come from the controller. Keeping the old values is safest **[inferred]**;
   the AP firmware's use of `unifi.version` is unknown.
