# UniFi inform protocol: controller side (UAP)

How a UniFi access point talks to its controller, as far as ap-coordinator-lite needs to know
it. Written 2026-11-05.

**Versions this was verified against:** UniFi Network Application **10.6.109** as the
controller, APs **U7 Pro Max** (`U7PROMAX`, sysid 42646) on firmware **8.7.11.19419**. Live
traffic: a 4-minute capture of two APs (162 request/response pairs), decoded with
`cmd/informdump`. Only `noop` replies occurred in that capture; nothing was provisioned during
it. Later observations (provisioning by ap-coordinator-lite, quick scans) are dated where they
appear.

## Conventions

- Statements are marked **[LIVE]** (seen on the wire, or in files and logs on the APs or the
  old controller host), **[AP]** (read from the AP's own scripts, binaries' log strings or
  files, without running the feature), or **(not verified on the wire)**: the expected
  behaviour of the UniFi Network Application that ap-coordinator-lite relies on but that hasn't
  been observed in traffic yet.
- **(inferred)** marks an interpretation of evidence rather than something observed directly.
- Anything the implementation doesn't need has been left out. Where this doc says "the
  controller" it means the UniFi Network Application; ap-coordinator-lite is named as such.

## TL;DR for the implementer

- Endpoint `POST /inform` on :8080, body `application/x-binary`, reply 200 with the same content
  type. Encrypt the reply with **the key that decrypted the request**, GCM (`flags 0x09`) if the
  request was GCM, else CBC (`0x01`); never compress. Unknown MAC → **404**; undecryptable → **400**.
- Every reply is JSON with `_type` and `"server_time_in_utc": "<ms as string>"`.
- Steady state (all that happened live): full inform → `{"_type":"noop","interval":10..14,
  "fingerprint":[{"mac":…}…],"live_update":false,"include_blocks":["multicast","pathmon"]}`;
  notification inform (`inform_as_notif`) → `{"_type":"noop"}` with no interval.
- Provisioning is driven by a single string compare: inform `cfgversion` ≠ stored `cfgversion` →
  one `setparam` carrying `cfgversion`, `system_cfg`, `blocked_sta`, `mgmt_cfg` together.
  cfgversion is 16 random hex chars; `cfgversion_effective/_saved` are only reporting.
- `mgmt_cfg` is a `key=value\n` string: `capability`, `selfrun_guest_mode`, `cfgversion`,
  `led_enabled`, `stun_url`, `mgmt_url`, [`authkey` only when handing over a new key],
  [`inform_url` only to move the AP], `use_aes_gcm=true`, `report_crash=true`.
- Adoption: default-key inform from an "adopting" MAC → `setparam{mgmt_cfg with authkey=<new 32
  hex>}` encrypted with the default key; the next inform arrives under the new key and gets the
  full `setparam`.
- Takeover: reuse each AP's existing authkey, keep GCM, import the current `cfgversion`, serve
  the URL the AP already has. Then nothing changes on the AP until you choose to provision.

## 1. Wire envelope (summary) — [LIVE]

Implemented and verified in `internal/inform/packet.go`; summarised here for completeness.

- 40-byte big-endian header: `"TNBU"`, packet version `0`, 6-byte MAC, 2-byte flags, 16-byte
  IV/nonce, data version `1`, payload length; then the payload.
- Flags: `0x01` encrypted, `0x02` zlib, `0x04` snappy, `0x08` AES-GCM. Treat both compression
  bits set as invalid.
- **Device → controller** (live): flags `0x0b` = encrypted + zlib + GCM. GCM uses the 16-byte IV
  as nonce, a 16-byte tag appended to the ciphertext, and the **whole 40-byte header** as AAD.
- **Controller → device** (live): never compressed. If the request had the GCM bit, the reply
  is flags `0x09`, a fresh random 16-byte IV, `datalen = len(json)+16`, and the AAD is the
  reply's own 40-byte header (built with that datalen, before the ciphertext is appended).
  Otherwise the reply is flags `0x01` (AES-128-CBC, PKCS#7), `datalen = len(ciphertext)`
  (not verified on the wire: all live traffic was GCM). The reply header reuses the request's
  MAC field. The key is always **the key that successfully decrypted this request**, even when
  the reply hands the device a new key.
- ap-coordinator-lite rejects plaintext informs (flag bit 0 clear) and any data version other
  than `1`.

## 2. HTTP request handling

### 2.1 Transport — [LIVE]

| Item | Value |
|---|---|
| URL | `POST http://<controller>:8080/inform`. Only POST makes sense. |
| Request headers (live) | `User-Agent: AirControl Agent v1.0`, `Content-Type: application/x-binary`, `Accept: */*`, `Content-Length`. Nothing else. |
| Response headers (live) | `Content-Type: application/x-binary`, `Content-Length`, `Date`. Status 200. |
| Body limits | ap-coordinator-lite rejects bodies shorter than the header or larger than 10 MiB with 400. |

Timing (live): each AP sends a **full inform** every `interval` seconds as returned in the previous
reply (measured gap = interval + 0.4 s, for all 38 full-inform pairs). **Notification informs**
(§8) are sent in between, whenever an event happens, and don't reset that timer. Server handling
time in the capture was 2–12 ms.

### 2.2 Status codes (not verified on the wire)

| Situation | Status / reply |
|---|---|
| Bad magic, bad header, data version ≠ 1, invalid JSON, both compression flags | 400 |
| No candidate key decrypts it (wrong key) | 400 |
| Device known to use GCM, but the inform is CBC | treat as wrong key: 400 (no downgrades) |
| Header MAC ≠ payload `mac` | 400 |
| MAC unknown to the controller | record as a **pending (discovered) device**, reply **404** |
| Default key used by a known device that is **not** being adopted | 404 |
| Device the admin asked to forget | `{"_type":"setdefault"}` (factory reset). ap-coordinator-lite never sends this. |

What the AP does on 404/400 is unknown. **(inferred)** It keeps informing at its own default
rate and shows the controller as unreachable; a 404 does *not* reset it (a factory reset is only
`setdefault`). ap-coordinator-lite answers 404 for unknown MACs.

### 2.3 Key selection

1. Look up the device by header MAC.
2. Known device: try its stored authkey, then the default key
   `ba86f2bbe107c7c57eb5f2690775c712` **only** if an adoption is in progress for that MAC.
   Unknown MAC: try the default key (so a factory-default AP can be listed as pending).
3. The first key that decrypts wins and is used for the reply.
4. Once a device has informed with GCM, CBC informs from it are rejected.

## 3. Responses

All replies are a JSON object with a `_type` string and
`"server_time_in_utc": "<epoch ms as a decimal STRING>"` — **[LIVE]**: e.g.
`"server_time_in_utc": "1793874109452"`. Field order in the JSON doesn't matter; live order was
`_type, interval, fingerprint, live_update, include_blocks, server_time_in_utc`.

`_type` values relevant to APs: `noop`, `setparam`, `upgrade`, `reboot`, `cmd`, `setdefault`.

### 3.1 `noop` — [LIVE]

Three shapes occur:

1. **Full inform, steady state.** Live example (MAC list shortened):
   ```json
   {"_type":"noop","interval":14,
    "fingerprint":[{"mac":"<client mac 1>"},{"mac":"<client mac 2>"}],
    "live_update":false,
    "include_blocks":["multicast","pathmon"],
    "server_time_in_utc":"1793874109452"}
   ```
   - `interval` (int, seconds) — always present. See §3.1.1.
   - `fingerprint` (array) — present when the inform had `"fingerprint_req": true`. See §10.
   - `live_update` (bool) — always present, always `false` for APs.
   - `include_blocks` (array of string) — always present. See §10.
2. **Notification inform** (`inform_as_notif: true`) — `{"_type":"noop"}` + `server_time_in_utc`,
   **no interval**. Live: all 42 notifications got exactly
   `{"_type":"noop","server_time_in_utc":"…"}`.
3. **Fallback** — `{"_type":"noop","interval":10}` is a safe reply when something goes wrong
   while building a reply (ap-coordinator-lite's choice).

#### 3.1.1 How `interval` is chosen

The controller asks each AP to inform again after `interval` seconds and the AP obeys
(measured). Live values were 10, 11, 12, 13 and 14 with two APs. That matches the rule
ap-coordinator-lite uses for small sites (not verified beyond those values):

```
N = number of connected devices
interval = max(N*5 + floor(rand()*5), 10)        # for N < 18
```

Larger sites get longer intervals (around 60–90 s); not relevant here. Any value works: the AP
just informs that often. "Interval missing" (notification replies) means "keep your current
schedule".

### 3.2 `setparam`

A `setparam` carries any subset of these keys; all config blobs are **strings** of
`key=value\n` lines, not JSON objects:

| Key | Type | Meaning |
|---|---|---|
| `mgmt_cfg` | string | management config, §4 |
| `system_cfg` | string | full device config (radios, WLANs, …) — see `docs/system-cfg.md` |
| `cfgversion` | string, 16 hex | the version the device must report after applying `system_cfg` |
| `blocked_sta` | string | blocked client MACs joined with `\n`, `""` if none |
| `interval` | int | next inform interval (only on the "just connected" reply, §3.2.3) |
| `cfgtimeout` | int | (not verified on the wire) `300` when "test and commit" is enabled: (inferred) the device rolls back if it can't reach the controller within that time. ap-coordinator-lite doesn't send it. |
| `server_time_in_utc` | string | as on every reply |

#### 3.2.1 Full provisioning (cfgversion mismatch)
```json
{"_type":"setparam",
 "cfgversion":"<stored cfgversion>",
 "system_cfg":"<…>\n",
 "blocked_sta":"aa:bb:cc:dd:ee:ff\n11:22:…",
 "mgmt_cfg":"capability=notif,notif-assoc-stat\n…cfgversion=<same>\n…",
 "server_time_in_utc":"…"}
```
`mgmt_cfg`, `system_cfg` and `blocked_sta` are **always sent together** in one message, and the
`cfgversion` inside `mgmt_cfg` equals the top-level `cfgversion`. No `interval` key. Verified
working when ap-coordinator-lite took over provisioning of both APs on 2026-11-05: the AP
applies it and its next inform reports the new cfgversion.

#### 3.2.2 mgmt-only
`{"_type":"setparam","mgmt_cfg":"…"}` — used as the first reply to an adopting device (§6), and
by the controller to rotate a device's key or change management settings (not verified on the
wire).

#### 3.2.3 "Just connected" — [LIVE artefact]
When an adopted device informs for the first time after the controller restarted, or after it
was marked disconnected, the controller replies:
```json
{"_type":"setparam","blocked_sta":"<macs joined by \n>","interval":12,"server_time_in_utc":"…"}
```
Both APs' `/etc/persistent/cfg/mgmt.setparam.backup` held exactly this message
(`{"_type": "setparam", "blocked_sta": "<blocked client mac>", "interval": 12, "server_time_in_utc": "<ms>"}`),
so the AP persists the last setparam it received. ap-coordinator-lite doesn't need to send it.

### 3.3 `upgrade` — see §7.

### 3.4 `reboot` (not verified on the wire)
```json
{"_type":"reboot","reboot_type":"soft"}
```
`reboot_type` `"soft"` reboots the AP (**(inferred)** `"hard"` is a PoE power-cycle, only
meaningful for switch-powered devices). An optional `delay` is **a string** of seconds. The
AP's `mcad` has a `[reboot] reboot` handler [AP]. ap-coordinator-lite's memory watchdog sends
this only when its reboot mode is switched on (`docs/memory.md`).

### 3.5 `setdefault`
`{"_type":"setdefault"}`: factory-reset the device. Never send it except on purpose;
ap-coordinator-lite doesn't.

### 3.6 `cmd`
`{"_type":"cmd","cmd":"<name>", …args}`. The ones relevant here:

| `cmd` | Extra fields | Purpose |
|---|---|---|
| `quick-scan` | `scan-band` (int 0/1/2), `scan-bw` (int MHz) | per-band airtime scan on the serving radio (§13). Used by ap-coordinator-lite. |
| `spectrum-scan` | `spectrum-cfg` (a `system_cfg`-format string) | "Full" airtime scan of every band; **disconnects all clients** (§13). Not implemented. |

Other commands exist (locate LED, kick client, crash-log retrieval and so on); none is
implemented. The AP acknowledges some commands with a notification inform
(`notif_reason:"cmd"`, payload with `event_string`, `status`, `status_details`, `session_id`)
(not verified on the wire).

### 3.7 One command per inform

ap-coordinator-lite queues commands per device and sends at most one, as the reply to the next
*full* inform, after the cfgversion check. The controller's own replies also carry its task
bookkeeping fields (`device_id`, `datetime`, `_id`); the AP ignores them (inferred), so
ap-coordinator-lite leaves them out.

### 3.8 Making the AP inform now

The AP reports `"connect_request_ip"` (string) and `"connect_request_port"` (**string**, e.g.
`"48490"`) in every inform [LIVE]. The controller can use these to make the AP inform
immediately instead of waiting for the interval; the same UDP service (port 3478) answers STUN
Binding Requests for the `stun_url` in `mgmt_cfg`. ap-coordinator-lite doesn't implement this and
accepts the interval latency (≤14 s).

## 4. `mgmt_cfg`

### 4.1 What the controller sends (not verified on the wire, consistent with the AP's files)

Lines are `key=value\n` — **no `mgmt.` prefix on the wire**; an option that's unset produces no
line. Order:

| # | Line | Value | Condition |
|---|---|---|---|
| 1 | `capability=notif,notif-assoc-stat` | constant for APs | always |
| 2 | `selfrun_guest_mode=pass` | `"pass"` (default) or `"off"` | always |
| 3 | `cfgversion=<16 hex>` | the stored cfgversion at the time of generation | always |
| 4 | `led_enabled=true\|false` | from the device's LED override, else the site LED setting | always for these APs |
| 5 | `stun_url=stun://<host>:3478/` | host = inform host | always |
| 6 | `mgmt_url=https://<host>:8443/manage/site/<site name>` | site *name* (e.g. `default`); port omitted if 443 | always |
| 7 | `authkey=<32 hex>` | the device's stored key | **only if** the inform just received used a different key (adoption or key rotation, §6) |
| 8 | `inform_url=http://<host>:<port>/inform` | | only to move the AP to a new URL |
| 9 | `use_aes_gcm=true` | constant | always |
| 10 | `report_crash=true` | constant | always |

So in steady state (with `<host>` = the controller's address):
```
capability=notif,notif-assoc-stat
selfrun_guest_mode=pass
cfgversion=<cfgversion>
led_enabled=true
stun_url=stun://<host>:3478/
mgmt_url=https://<host>:8443/manage/site/default
use_aes_gcm=true
report_crash=true
```

The inform host is the host of the device's current inform URL; the port is that URL's, else 8080.

### 4.2 What the AP stores — [LIVE]

`/etc/persistent/cfg/mgmt` on both APs (secrets redacted):
```
mgmt.is_default=false
mgmt.led_enabled=true
mgmt.cfgversion=<cfgversion>
mgmt.cfgversion_effective=<cfgversion>
mgmt.cfgversion_saved=<cfgversion>
mgmt.cfgtimeout=0
mgmt.authkey=<redacted>
mgmt.selfrun_guest_mode=pass
mgmt.capability=notif,notif-assoc-stat
mgmt.use_aes_gcm=true
mgmt.report_crash=true
mgmt.is_setup_completed=false
mgmt.servers.1.url=http://<host>:8080/inform
stun_url=stun://<host>/
mgmt_url=https://<host>:8443/manage/site/default
```
Compared with §4.1:
- The AP prefixes most received keys with `mgmt.`, but keeps `stun_url` and `mgmt_url` unprefixed.
- `stun_url` on the AP has **no port**, although the controller is expected to send `:3478`.
  **(inferred)** the AP normalises the default STUN port away. Not important.
- Device-owned keys the controller never sends: `mgmt.is_default`, `mgmt.cfgversion_effective`,
  `mgmt.cfgversion_saved`, `mgmt.cfgtimeout` (0 = no test-and-commit), `mgmt.is_setup_completed`,
  and `mgmt.servers.1.url` — the inform URL, which was set at adoption (`set-inform`) and is only
  changed when the controller sends `inform_url=` (row 8). **(inferred)** Sending `inform_url=` is
  how a controller moves an AP to a new URL; ap-coordinator-lite doesn't send it.
- `authkey` is present on the AP even though the steady-state `mgmt_cfg` doesn't contain it:
  the AP keeps keys it isn't re-sent.

## 5. cfgversion and provisioning

### 5.1 Format and generation
- `cfgversion` = 16 random lowercase hex chars. It is not a hash of the config.
- A new cfgversion is generated whenever *anything* that affects the device's config changes
  (WLANs, networks, settings, blocked clients, a forced re-provision).

### 5.2 Decision on each full inform
```
expected = stored cfgversion
reported = inform.cfgversion
if expected != reported:
    reply = full setparam (§3.2.1) with cfgversion=expected
else:
    (nothing to provision; steady state)                # LIVE: both APs, every inform
```
The comparison is plain string equality; `cfgversion_effective` and `cfgversion_saved` are
**not** used for the decision. Notification informs skip the check.

Order inside one full inform, in ap-coordinator-lite: device/key checks (§2) → cfgversion
mismatch → full setparam; else the next queued command (§3.7); else `noop`.

### 5.3 De-duplication
Not needed: ap-coordinator-lite generates a new cfgversion only when the config changes.

### 5.4 What the device reports afterwards — [LIVE] + (inferred)
Every inform carries `cfgversion`, `cfgversion_effective`, `cfgversion_saved` (strings). In steady
state all three equal the controller's value. After a `setparam` with `system_cfg` the AP
**(inferred, from the field names)** sets `cfgversion` to the new value as soon as it accepts the
message, `cfgversion_effective` once the config is applied, and `cfgversion_saved` once written
to flash (`mgmt.cfgversion_saved`). A mismatch between `cfgversion` and `cfgversion_effective`
means the apply failed or is pending.

### 5.5 The ap-coordinator-lite rule
- Store `cfgversion` per device. On a full inform: if `reported != stored` → send full setparam
  (`cfgversion`, `system_cfg`, `blocked_sta`, `mgmt_cfg` with the same cfgversion). Otherwise noop.
- On config change: generate a new 16-hex cfgversion and store it.
- Mark "applied" when the device reports `cfgversion == cfgversion_effective == stored`.
- To **take over without re-provisioning**, import the device's current cfgversion (from the
  old controller's export or from the first inform) as the stored value (§11).

## 6. Adoption (experimental in ap-coordinator-lite; nothing here verified live)

### 6.1 What a factory-default AP sends
**(inferred)** A reset AP informs to `http://unifi:8080/inform` (live `last_error_conns` on an
adopted AP shows it trying that URL as a fallback: "Unable to resolve
(http://unifi:8080/inform)") or to the URL given by `set-inform`, encrypted with the default key
`ba86f2bbe107c7c57eb5f2690775c712`, with `"default": true` in the payload. It may use CBC
(flags `0x03`) until told `use_aes_gcm=true`, so CBC must be accepted for unknown devices. The
reply must use the same mode and the default key.

### 6.2 Sequence (not verified on the wire)
1. **Unknown MAC informs** with the default key → listed as a pending device (MAC, model, IP,
   version, `default`). Reply **404**. An AP with `default:false` that isn't ours is managed by
   another controller and stays pending.
2. **Admin adopts** → the controller creates the device record with a fresh **authkey (32
   random hex)**, a new `cfgversion` and, for encrypted remote syslog, a `syslog_key` (64 hex).
3. **Next inform (still default key)** → reply, encrypted with the **default** key:
   ```json
   {"_type":"setparam","mgmt_cfg":"capability=…\nselfrun_guest_mode=pass\ncfgversion=<old>\nled_enabled=…\nstun_url=…\nmgmt_url=…\nauthkey=<new key>\nuse_aes_gcm=true\nreport_crash=true\n"}
   ```
   `authkey=` is included because the inform used a different key (the default key). A new
   cfgversion is then stored, so the one in that `mgmt_cfg` is already stale.
4. **Next inform (new key, now GCM)** → adoption complete; cfgversion mismatch → full
   provisioning setparam (§3.2.1).
5. From then on the default key is rejected for this MAC (404).

### 6.3 Key handling summary
- Candidate keys: a known MAC's stored key (plus the default key while adopting); for an
  unknown MAC, the default key.
- The new key reaches the AP only as the `authkey=` line in `mgmt_cfg`. The AP switches keys after
  applying it, so both keys must be accepted during the handover.

### 6.4 SSH adoption ("set-inform")
On the AP's shell, `set-inform <url>` (mca-cli) sets only the inform URL and leaves the default
key, i.e. the path in §6.2. The controller can also adopt over SSH by giving the AP both the URL
and the key at once (`syswrapper.sh set-adopt <inform_url> <authkey>`); the first inform after
that is already encrypted with the new key. Factory-default credentials are the well-known
vendor defaults; adopted APs use the site's device SSH credentials. ap-coordinator-lite does
not adopt over SSH.

### 6.5 Minimal ap-coordinator-lite adoption (experimental)
1. Unknown MAC + default key decrypts → store as pending (MAC, model, ip, version), reply 404.
2. Admin clicks Adopt → generate an authkey (32 hex, crypto/rand) and `cfgversion`; mark adopting.
3. Next inform with default key from that MAC → reply (same cipher mode, default key)
   `setparam{mgmt_cfg incl. authkey=<new>, use_aes_gcm=true}`; set a new cfgversion.
4. Next inform decrypts with the new key → mark adopted; cfgversion differs → full setparam.
5. Keep accepting the default key for that MAC only while adopting.

## 7. Firmware upgrade (not implemented)

ap-coordinator-lite doesn't upgrade firmware. For reference (not verified on the wire), the
controller sends
```json
{"_type":"upgrade","version":"<target version>","url":"<firmware .bin URL>",
 "md5sum":"<hex>","sha256sum":"<hex>","server_time_in_utc":"…"}
```
with all values as strings. The AP reports progress as notification informs and the controller
detects completion when a later inform reports a different `version`; a full re-provision
follows every upgrade. Auto-upgrade is purely controller-side: nothing about it is sent to the
AP (no such key exists in `mgmt_cfg` or `system_cfg`).

## 8. Notification informs — [LIVE]

### 8.1 Shape and acknowledgement
A notification is a normal inform (same envelope, same key, same ~64 top-level fields as a full
inform minus the big tables: no `vap_table`, `radio_table`, `if_table`, `uplink`, `sys_stats`,
`satisfaction`, and no `fingerprint_req` — live) plus:

| Field | Type | Live values |
|---|---|---|
| `inform_as_notif` | bool | `true` |
| `notif_reason` | string | `"event"` (all 42 live) |
| `notif_payload` | object | see below |

Other `notif_reason` values exist (upgrade progress, command results, crash logs); none was
seen live.

**Acknowledgement:** for `notif_reason:"event"` the reply is `{"_type":"noop"}` (+
`server_time_in_utc`), no interval — verified on all 42 live notifications. Notifications skip
the cfgversion check and don't count as the periodic inform. **(inferred)** The AP doesn't
retry a notification that got a 200.

### 8.2 Kinds of event
A notification payload is identified by `notif_payload.event_string` (for example
`EVT_AP_QuickScanEvent`, §13) or by `notif_payload.message_type`. The client-connection events
are `message_type` **`STA_ASSOC_TRACKER`**, distinguished by `event_type`.

### 8.3 STA_ASSOC_TRACKER — [LIVE]

Live `notif_payload` (all values are **strings**, even numbers):
```json
{"message_type":"STA_ASSOC_TRACKER","op":"event","event_type":"soft failure","event_id":"514",
 "mac":"<client mac>","vap":"wifi1ap3",
 "assoc_status":"0","assoc_delta":"10000","auth_algo":"open","auth_delta":"0",
 "auth_rssi":"-64","avg_rssi":"-60","auth_ts":"2246938.309231","auth_utc":"1793874109.645301",
 "disassoc_reason":"8","sta_dc_reason":"…","ip_assign_type":"roamed","wpa_auth_delta":"…"}
```
Event types seen live (42 notifications, 4 min): `dns timeout` 19, `failure` 11, `soft failure`
5, `association` 5, `fixup` 1, `sta_roam` 1. `success` and `sta_leave` also exist (not seen).

| event_type | Fields seen live |
|---|---|
| `association` | assoc_delta, assoc_status, auth_algo, auth_rssi, auth_utc, event_id |
| `failure` | + auth_delta, auth_ts, deauth_reason, disassoc_reason, sta_dc_reason, wpa_auth_failures |
| `soft failure` | + avg_rssi, ip_assign_type, wpa_auth_delta, disassoc_reason, sta_dc_reason |
| `fixup` | assoc/auth/wpa_auth deltas, avg_rssi, dns_resp_seen, dns_responses, ip_assign_type, ip_delta |
| `sta_roam` | assoc_status, avg_rssi, event_id |
| `dns timeout` | assoc_status, dns_timeouts |

Field meanings (from the values seen; marked where inferred):

| Field | Meaning |
|---|---|
| `mac` | client MAC |
| `vap` | AP interface (e.g. `wifi1ap3`); look it up in the AP's `vap_table` for radio/channel/SSID |
| `event_id` | opaque ID; (inferred) links a `fixup` to the event it amends |
| `op` | always `"event"` |
| `*_delta` (`assoc`, `auth`, `wpa_auth`, `ip`, …) | (inferred) time spent in that connection stage, **microseconds** (live values are multiples of 10000) |
| `*_failures` (`wpa_auth`, …) | (inferred) failure counts per stage |
| `dns_timeouts`, `dns_resp_seen` (`yes`/`no`/`N/A`), `dns_responses` | DNS health as seen by the AP |
| `auth_rssi`, `avg_rssi` | dBm |
| `auth_algo` | `open`, `ft` (fast roaming), … |
| `ip_assign_type` | `dhcp`, `roamed`, `N/A` (live) |
| `auth_ts` | AP uptime seconds (float) |
| `auth_utc` | epoch seconds (float); ap-coordinator-lite uses it as the event time for `association` |
| `deauth_reason`, `disassoc_reason`, `sta_dc_reason` | (inferred) 802.11 reason codes |

ap-coordinator-lite stores these events as-is and builds its own views and scores from them
(`docs/experience-score.md`); none needs a reply beyond `noop`.

## 9. Stats — [LIVE]

### 9.1 Satisfaction is computed by the AP
Every full inform carries, per client in `vap_table[].sta_table[]`: `satisfaction` (int 0–100),
`satisfaction_real` (int), `satisfaction_reason` (int bitmask), `satisfaction_subscores`
(16 ints, −1 = n/a), `anomalies` (int bitmask). Per VAP: `satisfaction`, `satisfaction_real`
(−1 with no clients), `avg_client_signal`, `num_sta`. Top level: `satisfaction`,
`satisfaction_real`.

**[LIVE, 722 client samples]**: `satisfaction == min(subscores ≥ 0)` in every sample, and
`satisfaction_reason == 1 << (index of that minimum)` when it is below 100, else `0`
(seen: 0, 2 = index 1, 1024 = index 10, 2048 = index 11). Indices 0, 2, 5, 6, 7 were always −1.
The meaning of the 16 indices is unknown. So the per-client "satisfaction" is the AP's own;
the controller only averages it. ap-coordinator-lite computes its own documented score instead
(`docs/experience-score.md`).

### 9.2 Useful fields in a full inform
- **Client** (`sta_table` entry, counters are cumulative): `rx_bytes`, `tx_bytes`, `rx_packets`,
  `tx_packets`, `rx_retries`, `tx_retries`, `rx_mcast`, `wifi_tx_attempts`, `wifi_tx_dropped`;
  gauges `rssi`, `signal`, `noise`, `rx_rate`, `tx_rate` (kbps), `satisfaction`, `anomalies`.
- **AP** (`vap_table`): per VAP counters `rx/tx_{packets,bytes,errors,dropped}`, `rx_crypts`,
  `rx_frags`, `tx_retries`, `mac_filter_rejections`, `wifi_tx_attempts`, `wifi_tx_dropped`,
  `num_sta`, `satisfaction`; `radio_table[].athstats` → `cu_total`, `cu_self_rx`, `cu_self_tx`,
  `cu_interf` (channel utilisation, %); `system-stats.{cpu,mem}` or `sys_stats`
  (`mem_used/mem_total`, `loadavg_5`); `uptime`.
- **Device identity and state**: `serial, ip, version, required_version, kernel_version,
  architecture, hash_id, board_rev, internet, model, antenna_table, scan_radio_table,
  ethernet_table, *_caps, country_code, uptime, locating, connect_request_ip/port`, and
  `fingerprint` (the SSH host key fingerprint, `"SHA256:…"`).

## 10. `fingerprint`, `include_blocks` and friends in `noop` — [LIVE]

- **`fingerprint`** is the controller **pushing** what it knows about each client back to the AP,
  not asking for anything. The AP asks for it with `"fingerprint_req": true` (present on all live
  full informs). The list holds every client currently associated with this AP, each as
  `{"mac": …}` plus, optionally, device-type fields (`dev_cat`, `dev_vendor`, `os_name`, …) the
  controller knows. Live: only `mac` was ever present (18–19 entries per AP). **(inferred)** The
  AP uses it for client display/naming features; omitting it is safe. ap-coordinator-lite omits
  it.
- **`include_blocks`** = optional inform sections the controller wants in the next full inform.
  Live for APs: `["multicast","pathmon"]`. Live full informs contained `pathmon` but no
  `multicast` key, so the AP only includes a block when it has data. pathmon (gateway/internet
  latency, jitter, loss per target) is useful; ap-coordinator-lite sends the live pair.
- **`exclude_blocks`**: not sent to APs. Omit.
- **`live_update`**: always `false` for APs.

## 11. Taking over from the existing controller — what must be preserved

Device-side state that determines whether the AP stays happy (from §2–§6):

| Item | Where it lives | What ap-coordinator-lite must do |
|---|---|---|
| **authkey** | AP `mgmt.authkey`; old controller's device record (`x_authkey`) | Decrypt and reply with the **same** key (the importer copies it). Never include `authkey=` in `mgmt_cfg` unless rotating. |
| **GCM** | AP `mgmt.use_aes_gcm=true` | Reply GCM (flags `0x09`) to GCM informs. Keep `use_aes_gcm=true` in every `mgmt_cfg`. |
| **cfgversion** | AP `mgmt.cfgversion*`; old controller's device record | Import the current value (or take it from the first inform). Then no provisioning happens until you change something. A different stored value triggers a full `setparam`, i.e. a Wi-Fi restart with *your* `system_cfg`. |
| **inform URL** | AP `mgmt.servers.1.url = http://<host>:8080/inform` | Serve `/inform` on that address/port, or move the AP (SSH `set-inform`, or `inform_url=` in `mgmt_cfg`). Don't send `inform_url=` by accident. |
| **controller IP inside `system_cfg`** | e.g. `syslog.remote.ip=<host>`, `netconsole.host` (AP `/tmp/system.cfg`) | See `docs/system-cfg.md`; only matters when ap-coordinator-lite provisions. |
| `syslog_key`, `x_vwirekey` | old controller's device record | Used inside `system_cfg` (encrypted remote syslog, wireless uplink). Imported. |
| site SSH credentials | old controller's site settings (`mgmt`) | Written into `system_cfg` (`users.1`); imported. |

Things that cause re-adoption/reset and must be avoided: replying `setdefault`; answering 404/400
persistently (the AP then shows the controller as unreachable and walks its fallback list — live
`last_error_conns` shows it trying `http://unifi:8080/inform` and an old Docker-internal container
IP when the primary failed); sending a `mgmt_cfg` with a different `authkey` that you don't then use.

Minimal steady-state server:
1. Look up key by header MAC → decrypt (GCM) → JSON.
2. Check header MAC == payload `mac`.
3. If `inform_as_notif`: store/log `notif_payload`, reply `{"_type":"noop"}`.
4. Else: update device state/stats; if `cfgversion != stored` reply full `setparam`; else if a
   command is queued reply with it; else reply
   `{"_type":"noop","interval":N,"live_update":false,"include_blocks":["multicast","pathmon"]}`.
5. Always add `server_time_in_utc` (string ms) and encrypt the reply with the same key and mode.

## 12. Open questions

1. AP behaviour on persistent 404/400 (does it eventually fall back to `http://unifi:8080/inform`
   only, or factory-reset itself?) — needs a test on one AP.
2. Where an AP learned a Docker-internal controller IP that appears in its `last_error_conns`
   — it isn't in its persisted `mgmt` or `system.cfg`.
3. Exact AP semantics of `cfgversion_effective` vs `cfgversion_saved` after a `setparam`
   (inferred: applied vs persisted).
4. Why the AP's `stun_url` lacks `:3478`.
5. Meaning of the 16 `satisfaction_subscores` indices and the `anomalies` bits.
6. Whether a factory-default U7 Pro Max on 8.7.11 informs with CBC or GCM (affects adoption;
   ap-coordinator-lite supports both).

## 13. RF scans (`quick-scan` and `spectrum-scan`) — [AP] + [LIVE]

Researched 2026-11-05 from live informs, the old controller's logs, the controller web UI's
visible behaviour, and read-only inspection of one AP (U7PROMAX, 8.7.11.19419). Extra marker:
**[LOG]** = the old controller's `server.log`.

### 13.1 Summary

- There are two scan commands. The controller UI calls both "Airtime Scan":
  - **`quick-scan`** ("Quick"): one band per command, at one channel width. Runs on that band's
    **client-serving radio**. The UI shows no client-impact warning, and the controller runs it
    on its own **every night at 03:00** (site time) [LOG].
  - **`spectrum-scan`** ("Full"): every band, every width. The UI warns *"A scan may take
    more than 5 minutes. All clients using this AP will be disconnected and the AP will be
    offline for the duration of the scan."*
- The dedicated scan radio (`wifi3`/`scan0`, `scan_radio_table`) is **not used by either
  command**. The AP's scripts skip it on purpose. [AP]
- The results for both commands go in `radio_table[].spectrum_table`. `spectrum_table_time` is
  the table's **age in seconds**. A quick scan also sends one `EVT_AP_QuickScanEvent`
  notification per channel.
- U7PROMAX qualifies for both commands: `wifi_caps` = `0xe97ebedd` (bit 16 set = spectrum
  scan), `wifi_caps2` = `0x6ffd` (bit 128 set = quick scan). [LIVE, both APs] (The meaning of
  those bits is inferred from which UI options appear.)
- **ap-coordinator-lite implements only `quick-scan`.** `spectrum-scan` needs a second generated
  config and takes the AP off the air.

### 13.2 How the controller UI uses them

The Airtime Scan panel has a **Quick / Full** toggle; Quick is the default on a U7PROMAX.
Quick scans one band at the radio's currently configured width; Full asks for confirmation
first. The Channel AI page also offers a site-wide quick scan of one band on every capable AP.
(Not needed by ap-coordinator-lite; listed so the behaviour is recognisable.)

### 13.3 The inform reply

**quick-scan** (the shape ap-coordinator-lite sends; not verified against a controller capture):
```json
{"_type":"cmd","cmd":"quick-scan","scan-band":1,"scan-bw":80,"server_time_in_utc":"…"}
```

| Field | Type | Values |
|---|---|---|
| `scan-band` | int | `0` = 2.4 GHz (`ng`), `1` = 5 GHz (`na`), `2` = 6 GHz (`6e`) |
| `scan-bw` | int, MHz | ng: 20, 40 · na: 20, 40, 80, 160, 240 · 6e: 20, 40, 80, 160, 320. ap-coordinator-lite rejects anything else. The AP turns na/240 into 320 [AP]. |

The default widths, used by the nightly scans: **ng 20, na 80, 6e 160** (they match the widths
in the APs' live tables, §13.5).

**spectrum-scan** carries `"spectrum-cfg"`: a whole `system_cfg`-style document in which every
radio's client WLANs are replaced by a scan-only configuration (not verified on the wire). Not
implemented.

### 13.4 What the AP does — [AP]

`mcad` handles `quick-scan`: it reads `scan-band` and `scan-bw`, logs
`[quick-scan] band/bw: %d %d` and skips if a scan is already running. It then runs
`syswrapper.sh airtime-scan <band> <bw>` (inferred from the strings in `mcad`), which calls
`ath_quick_airtime_scan` in `/usr/etc/platdep_funcs.sh`:

1. It touches `/var/run/quickscan.start`.
2. It loops over `wifi0..wifi3`. It **skips any radio that has both `2g_maxchwidth` and
   `5g_maxchwidth`** ("monitor radio"). That is `wifi3`, the scan radio (2g=40, 5g=160,
   6g=160).
3. For the requested band it picks the radio that covers it; the first match wins:
   - band 0 → `wifi0`
   - band 1 → `wifi1` (`wifi2` can also do 5 GHz but comes second)
   - band 2 → `wifi2`
4. It runs `ubntquickscan -i wifiN -j <first VAP in /var/run/wifiN_devnames> -y <bw>` in the
   background. The VAP is an existing **client VAP**, e.g. `wifi1ap2`. It only creates a
   temporary `airtime<wifiN>` VAP if the radio has none.

`ubntquickscan` (`/usr/sbin`) drives the radio driver's offload scan. For each channel it sends
a notification event:
```json
{"event_string":"EVT_AP_QuickScanEvent","radio":"<band, e.g. na>","radio_name":"wifi1",
 "channel":36,"width":80,"center_freq":5210,"interference":-84,"utilization":5}
```
(Key names and integer types from the binary's format string; the `radio` value being the band
code is inferred.)

It writes `/var/run/rftable_<wifiN>` (`{"spectrum_table":[…]}`, merged by channel and width) and
`rftable_<wifiN>.timestamp`, which holds **the AP's uptime at the scan**. It also uses
`.start`, `.complete`, `.temp` and `.pre_abnormal`/`.abnormal` marker files.

Live evidence: the inspected AP's `rftable_wifi{0,1,2}` and their `.timestamp` files were dated
**2026-10-30 03:00**. `wifi1`'s timestamp was `1702000`, the uptime then was `2263688`, and the
difference (561688 s) equalled the inform's `spectrum_table_time`.

`spectrum-scan` (AP side):
1. `mcad` writes `spectrum-cfg` to `/tmp/spectrum.cfg`.
2. `syswrapper.sh spectrum-scan` runs `ubntquickscan … -a` (**all bandwidths**) on **every**
   non-monitor radio **at the same time**, creating temporary `airtime<wifiN>` VAPs where a
   radio has none.
3. While `/var/run/spectrum-scan.start` exists, `mcad` refuses to apply a `setparam`
   (`[spectrum-scan] skipped: already in progress, no apply-config`).
4. It finishes with `[event-reportok] complete spectral scan, resetting`, and has a watchdog
   (`[event] spectral scan timed out, resetting`).

### 13.5 What the AP reports — [LIVE] + [AP]

| Where | Field | Meaning |
|---|---|---|
| top level | `spectrum_scanning` | bool, always present (`false` live). (inferred) True while `/var/run/spectrum-scan.start` exists |
| top level | `quickscan_scanning` | bool. **Absent when idle** [LIVE]. True while a quick scan runs |
| `radio_table[]` | `spectrum_table` | list, one entry per scanned channel/width: `channel`, `width`, `center_freq`, `utilization` (%), `interference` (dBm), `total_samples`, `perf_index`, `interference_type` (list), `other_bss_count` |
| `radio_table[]` | `spectrum_table_time` | **age of the table in seconds** (AP uptime minus `rftable_<wifi>.timestamp`). Grows by about 1 s per second. Both APs were at about 561,500 s on 2026-11-05, i.e. last scanned **2026-10-30 03:00 UTC** |
| `radio_table[]` | `spectrum_scanning_abnormal` | (inferred) per-radio flag from `rftable_<wifi>.abnormal` |
| notification | `EVT_AP_QuickScanEvent` | one per channel during a quick scan (§13.4), arriving as `notif_reason:"event"` (§8). Reply `noop` |

The live table held exactly the nightly default widths:
- 2.4 GHz: ch 1–13 at 20 MHz;
- 5 GHz: 36/52/100/116/132/149 at 80 MHz (one per 80 MHz block);
- 6 GHz: 1/33/65 at 160 MHz.

A scan at a different width adds entries keyed by channel and width instead of replacing the
table (inferred from the `%d_%d` key format in `ubntquickscan`).

### 13.6 Deciding a scan is done

- **Quick scan.** "Done" = a full inform without `quickscan_scanning:true` after one with it.
  **Race:** the inform that collects the command was built before the AP started, so it
  reports not-scanning; don't treat that first inform as the end of the scan.
- **Spectrum scan.** "Done" = an inform reporting `spectrum_scanning:false` after `true`.
- **Nightly schedule** [LOG]: the old controller ran quick scans at 03:00 site time on
  2026-09-27/28/29 and **2026-10-30**, bands in the order:
  - `na`/80 at +0 s;
  - `ng`/20 at +12 to +16 s;
  - `6e`/160 at +43 to +47 s.

  It sent each band to all capable APs at once and waited for it before starting the next.

### 13.7 Duration and client impact

| | quick-scan | spectrum-scan |
|---|---|---|
| Radio used | the band's **serving radio** (`wifi0`/`wifi1`/`wifi2`) through an existing client VAP. **Not** `wifi3`/`scan0` [AP] | all three serving radios at once [AP]. Not `wifi3` [AP] |
| Config change | none [AP] | client WLANs replaced for the duration; `setparam` is blocked meanwhile [AP] |
| Clients | (inferred) stay associated. A single radio can only measure other channels by leaving its own, so expect short off-channel gaps on that band while it sweeps. The controller UI gives no warning and runs it unattended nightly. **Not measured.** | **disconnected for the whole scan** (UI warning) |
| Duration | [LOG] the old controller saw 5 GHz/80 finish within 12–16 s and 2.4 GHz/20 within 27–31 s of sending (upper bounds that include inform latency). 6 GHz end not logged. | "may take more than 5 minutes" (UI). AP watchdog exists, value unknown |

Confidence: **high** that neither command uses the scan radio and that `spectrum-scan`
disconnects clients. **Medium** on the size of the quick-scan impact on clients. Before
scheduling quick scans, measure it once: during an idle period, ping a client on 5 GHz every
20 ms while sending one `quick-scan` (band 1, bw 80) to one AP.

### 13.8 What ap-coordinator-lite does

1. Implements `quick-scan` only. It sends `{"_type":"cmd","cmd":"quick-scan","scan-band":B,
   "scan-bw":W}` as the reply to the next full inform, validates `W` against the band's list in
   §13.3, and runs one band at a time per AP.
2. Treats the scan as **done** when either:
   - the AP has reported `quickscan_scanning:true` and then an inform comes without it; or
   - that radio's `spectrum_table_time` is smaller than the time since the command was
     delivered.

   It gives up after 2 minutes and doesn't trust the first inform after delivery.
3. Stores the `EVT_AP_QuickScanEvent` notifications as they arrive, as live per-channel
   progress, and takes the final table from `radio_table[].spectrum_table` with its age.
4. Doesn't build `spectrum-scan`.
5. Each AP's `radio_table` lists only the widths that were scanned, so a scan at a new width
   adds entries rather than replacing old ones. The RF page groups them by width.
