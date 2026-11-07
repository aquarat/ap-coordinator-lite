# Project notes

Dated, append-only log of decisions and non-obvious findings: the project's memory for humans
and coding agents alike. Add new entries at the bottom with a date and the firmware/model they
were verified on; correct an old entry by adding a new one that says so, rather than rewriting
history. Never write secrets here (put raw captures and exports in `research/private/`, which
is gitignored).

## 2026-11-05: findings from the first deployment

Verified on two **U7 Pro Max** APs, firmware **8.7.11.19419**, previously managed by UniFi
Network Application **10.6.109**. Both APs have been managed by ap-coordinator-lite since that
day.

**Inform protocol** (docs/protocol.md)

- Device→controller packets use flags `0x0b` (encrypted + zlib + AES-GCM), controller→device
  `0x09` (encrypted + GCM, uncompressed). GCM: the 16-byte header IV is the nonce, the 40-byte
  header is the AAD, the 16-byte tag is appended and counted in the length field.
- Two kinds of inform: full stats informs (every ~12–14 s, ~130 kB of JSON with
  `vap_table`/`radio_table`/`sta_table`) and event notifications (`inform_as_notif: true`,
  `STA_ASSOC_TRACKER` events: association, failure, soft failure, dns timeout, sta_roam).
  Notifications get a bare `noop` and never trigger provisioning.
- `cfgversion` is 16 random hex characters, not a hash. A controller provisions whenever the
  AP reports a different one, so ap-coordinator-lite issues a new cfgversion only when the
  rendered content changes (sha256 stored as `devices.cfghash`); re-rendering can't cause a
  provisioning loop.
- The provisioning `setparam` carries `cfgversion`, `system_cfg`, `blocked_sta` and
  `mgmt_cfg` together. `mgmt_cfg` is sent **without** the `mgmt.` prefix (the AP adds it).
  Never send `inform_url` unless you mean to move the AP.
- The first inform after a controller start gets `setparam{blocked_sta, interval}`.
- **When the pushed config equals the running one, the AP only bumps its cfgversion; nothing
  restarts.** Real changes (LED, WLAN removal, MAC ACLs) were applied in place, without a
  reboot and without clients dropping. This is what makes a safe takeover possible: the first
  managed push is byte-identical to what the AP already runs.
- The AP's own `satisfaction` is the minimum of its 16 `satisfaction_subscores`, and
  `satisfaction_reason` is `1 << index` of that minimum (722 samples). The subscores'
  meanings are unknown, which is why the project has its own score.
- When their primary inform URL failed, the APs also tried the old controller container's
  internal Docker IP, which isn't in their saved config. Origin unknown; harmless.

**Config generation** (docs/system-cfg.md)

- The generator reproduced both APs' running `/tmp/system.cfg` line for line and in order
  (1000 and 1052 lines) from the imported settings alone, before any push.
- VAP interface names (`wifiXapN`) and section indices are **stored**, not computed (Mongo
  `config_meta`). New WLANs get the lowest free indices and allocations are saved when pushed,
  so existing interfaces are never renamed.
- Lock-to-AP is rendered as a deny MAC ACL on every VAP of the *other* APs. A blocked client is
  pushed separately as `blocked_sta`.
- Every 6 GHz VAP is WPA3-SAE (no WPA2/WPA3 transition on 6 GHz).
- The controller's hidden `element-*` WLAN (UniFi Element adoption over Wi-Fi) is controlled by
  site setting `element_adopt.enabled`; turning it off removes three VAPs per AP and was applied
  without a reboot. On the test site a neighbour's IoT device had been retrying authentication
  on it every few seconds.
- POSIX TZ strings come from the controller's own table (London is `GMT0BST,M3.5.0,M10.5.0`,
  not tzdata's `…/1`), so only known zones are supported.
- `system.cfg` on two APs of one site differs only in device-specific parts (LED, channels,
  VAP numbering and order, MAC ACLs).
- Old controllers with `setting.mgmt.auto_upgrade=true` upgrade AP firmware at the configured
  hour. ap-coordinator-lite never upgrades firmware.

**Syslog, RF, memory** (docs/syslog.md, docs/rf.md, docs/memory.md)

- Remote syslog is AES-256-GCM per datagram with the per-device `syslog_key`, behind a 29-byte
  header that carries the device `hash_id`. Map datagrams by `hash_id`, never by source port.
  Volume swings with client behaviour: 5 to 210 lines/min per AP were seen.
- `spectrum_table_time` is the spectrum table's **age** in seconds, not an uptime. The APs
  don't refresh the table on their own; a controller's (nightly) `quick-scan` does.
- The U7 Pro Max has a dedicated fourth radio `wifi3` (`radio: scan`), but quick scans don't
  use it: they sweep on the band's client-serving radio. Radios: `wifi0` 2.4 GHz, `wifi1`
  5 GHz, `wifi2` 6 GHz.
- One AP leaked unreclaimable kernel memory at ~8 MB/day; `/proc/slabinfo` doesn't exist on
  this firmware, so the cache can't be named. A reboot freed it. Hence the memory watchdog.

**Implementation notes**

- `tcpdump -i any` on a Docker host sees every inform twice (NIC, then after DNAT); filter on
  the host address (`informdump -host`). gopacket's `LinkType` is a uint8, so LINUX_SLL2 (276)
  is read from the pcap header directly.
- Idle clients report the 1 Mbit/s management rate as their "last rate"; scoring that naively
  made them look bad. Rate, retries and drops are weighted by how much the client actually
  transferred.
- Events table: with ~1.3M rows (90 days at ~600/hour), 24 h views take ~0.05 s and 90 d views
  ~0.9 s, thanks to `IN (subquery)` filters on joined columns, a join-free count query, a
  covering index `events(ts, type)` and LIKE without LOWER().
- Static assets are versioned by content hash (`?v=`) so a deploy is never served a stale
  stylesheet from a browser or CDN cache.
- With stop-first container updates, make sure the node can pull the new image before the old
  container stops, or the controller is down until it can.

## 2026-11-07: Docker image tested

Built with `--no-cache` on arm64 (Docker 29.8.1). amd64 has not been built.
No APs were involved.

- The build works: 28.2 MB image, running as `nonroot`.
- The setup in `docs/deploy.md` works: a data directory owned by uid 65532 gives a healthy
  container, `/healthz` 200, UI 401 without forward-auth headers and 200 with them. Memory was
  7.3 MiB with an empty database.
- Without that directory (a named volume, or no `-v` at all) the container exited 1 with
  `store: schema: unable to open database file (14)`, because `VOLUME /data` was root-owned
  and the process isn't. Fixed: the image now creates `/data` owned by nonroot. No `-v`, a
  named volume (data kept across a new container) and a writable bind mount are all healthy.
  A bind mount the process can't write to still fails with that error, as `docs/deploy.md`
  explains.
- `-demo` works in the container (21.6 MiB), but Docker reports it unhealthy: the healthcheck
  uses inform `:8080`, which demo doesn't start. Left as it is. Startup took 32 s on 20 cores
  and the UI doesn't answer until the backfill finishes, so the log line and README now say
  it can take up to a minute.
