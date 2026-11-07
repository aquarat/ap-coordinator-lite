# Importing from an existing UniFi Network Application

ap-coordinator-lite takes over from a running UniFi Network Application by importing its
configuration from MongoDB, so the APs keep their WLANs, keys and settings and the first
managed push changes nothing. Verified with Network Application **10.6.109**; the
collections below have been stable across 10.x, but check the result in the UI before
switching any AP to managed.

The export contains every secret the controller has (WLAN passphrases, device auth keys, SSH
credentials). Keep it somewhere private, e.g. `research/private/` in a checkout (gitignored),
and delete it when you're done.

## Exporting

The controller's database is usually called `unifi` (time series live in `unifi_stat`, which
isn't needed). From the host or container running MongoDB:

```
for c in device wlanconf networkconf setting site user config_meta version_history diagnostics_config; do
  mongoexport -d unifi -c "$c" --jsonArray -o "$c.json"
done
```

(add `--port`, `-u`/`-p` and `--authenticationDatabase admin` if your MongoDB needs them; the
linuxserver.io image keeps the credentials in the Mongo container's environment). Then:

```
ap-coordinator-lite -db /data/ap-coordinator-lite.db -import /path/to/export
```

It prints how many devices, WLANs, networks, settings and clients were imported. Importing again
refreshes the configuration; ap-coordinator-lite keeps its own cfgversion once it has generated
one.

## Collections read

| Collection | Required | What is used |
|---|---|---|
| `site` | yes | The site named `default`; documents of other sites are ignored. `anonymous_id` is echoed in the AP config. |
| `device` | yes | One per AP. Identity (`mac`, `serial`, `model`, `name`), **`x_authkey`** (the inform key), `x_aes_gcm`, `cfgversion`, `inform_url`, `radio_table` (per-radio config: `channel`, `ht`, `tx_power_mode`, `min_rssi_enabled`, `antenna_gain`), `led_override*`, `x_vwirekey`, `syslog_key`, `hash_id`, `x_ssh_hostkey*`, `wlangroup_id_ng/na`, `mgmt_network_id`. Volatile stats fields are dropped. |
| `wlanconf` | yes | One per SSID: `name`, `x_passphrase`, `security`, `wpa_mode`, `wpa3_support`, `wpa3_transition`, `pmf_mode`, `wlan_bands`, `networkconf_id`, `fast_roaming_enabled`, `bss_transition`, `mlo_enabled`, `uapsd_enabled`, `proxy_arp`, `enhanced_iot`, `dtim_*`, `minrate_*`, `x_iapp_key` (802.11r key), `sae_*`, `no2ghz_oui`, `hide_ssid`, … A WLAN named `element-*` with `attr_hidden_id: element_wlan` is the controller's hidden adoption WLAN for UniFi Element devices. |
| `networkconf` | yes | Networks/VLANs the WLANs use (e.g. an untagged `Default` LAN and a `vlan-only` IoT VLAN). |
| `setting` | yes | Site settings keyed by `key`. Used: `mgmt` (device SSH user and password hash, `x_mgmt_key`, `led_enabled`, …), `country`, `locale` (timezone), `ntp`, `connectivity` (wireless uplink keys), `element_adopt`, `rsyslogd` (remote syslog), `radio_ai`, `super_identity`. |
| `user` | yes | Known clients: `mac`, `hostname`, `name`, `note`, `blocked`, `fixed_ap_enabled`/`fixed_ap_mac` (lock to AP), `use_fixedip`, `first_seen`/`last_seen`. |
| `config_meta` | optional, recommended | Per-device table of VAP interface names (`wifiXapN`) and section indices. The AP config refers to these, so importing them keeps interface names stable across the switch. |
| `version_history` | optional | The controller version, echoed in the AP config. |
| `diagnostics_config` | optional | The controller's copy of each AP's `system_cfg`; used only to recover the anonymous controller id. |

Not imported: `wlangroup`, `apgroup`, `usergroup`, `radiusprofile` (defaults only on a simple
site), `alert`, `rogue`, `admin_activity_log`, time series and backups.

## Useful files on an AP (for checking)

With SSH enabled on the AP (the credentials are in setting `mgmt`):

| Path | Content |
|---|---|
| `/tmp/system.cfg` | The `system_cfg` the controller pushed (identical to `/tmp/running.cfg`). |
| `/etc/persistent/cfg/mgmt` | The `mgmt_cfg`: `mgmt.authkey`, `mgmt.cfgversion`, `mgmt.use_aes_gcm`, `mgmt.servers.1.url`, `mgmt.led_enabled`, `mgmt.capability`, … |
| `/etc/persistent/cfg/mgmt.setparam.backup` | Last non-config setparam (e.g. `blocked_sta`, `interval`). |
| `/etc/hostapd/wifiXapN.cfg` | hostapd configs the firmware derives from system.cfg. |
| `mca-dump` (command) | The JSON the AP sends in a full inform. |

Comparing `/tmp/system.cfg` with the AP's page "View the config ap-coordinator-lite would push"
is the check to do before switching an AP to managed (docs/deploy.md).

## Not reproduced

Channel AI / radio AI, guest portal / hotspot, DPI, IPS, VPN, UniFi gateway and switch
features, cloud backup and access, the mobile app, WiFiman, Teleport, automatic firmware
upgrades. A site that relies on them isn't a good fit (yet).
