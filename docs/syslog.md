# Remote syslog from the APs (UDP 5514)

How the APs' "remote syslog" works on the wire, and ap-coordinator-lite's receiver.
Written 2026-11-05.

**Verified against:** APs **U7 Pro Max** firmware **8.7.11.19419**, previously managed by
UniFi Network Application **10.6.109**. Live traffic: a 3-minute capture from two APs
(112 datagrams, all decrypted). Markers: **[LIVE]** verified on the wire or on the AP,
**(inferred)** not verified directly.

## Summary

- One syslog line per UDP datagram, sent to `syslog.remote.ip:syslog.remote.port`
  (`192.168.1.57:5514`) from a random source port. **[LIVE]**
- With `syslog.remote.encrypt=enabled` (what the controller always pushes to devices
  with the `supportSyslogEncryption` capability) each datagram is **AES-256-GCM**
  encrypted with the device's `syslog_key`, behind a 29-byte cleartext header that
  carries the device's **`hash_id`**. **[LIVE]**
- Plaintext is classic BSD/RFC 3164-style: `<PRI>Mmm dd hh:mm:ss HOST PREFIX: TAG[PID]: MSG`,
  no trailing newline. **[LIVE]**
- The UniFi controller, as far as we could tell, only writes them to a per-device rolling
  text file (not verified on the wire).

## Sender (AP side) [LIVE]

The sender is the AP's patched OpenWrt/ubox `logread` (`/sbin/logread`, 16697 bytes,
links `libcrypto.so.3` and uses `EVP_aes_256_gcm` and `RAND_bytes`). The AP's config
plugin writes `/etc/sysinit/syslog.conf` from the `syslog.*` keys in `system.cfg`, and that
script adds this line to `/etc/inittab`, so init respawns it:

```
null::respawn:/sbin/logread -f -u -r 192.168.1.57 5514 -p /var/run/logread.remote.pid \
    -h U7Upstairs -E <syslog_key> -P 942a6f00102e,U7-Pro-Max-8.7.11+19419
```

| Flag | Meaning |
|---|---|
| `-f -u -r ip port` | follow the ubus log and stream it over UDP |
| `-h` | hostname in the syslog header (the device name with spaces removed, inferred) |
| `-E <hex>` | encrypt with this key: 64 hex chars, which is `syslog_key` |
| `-P <mac>,<model>-<version>` | text inserted after the hostname: MAC without separators, then model and firmware |

The same plugin also does `echo 7 > /proc/loglevel` (from `syslog.level=7`). `logread`
streams everything `logd` holds, including kernel messages (facility `kern`); it does no
level filtering of its own.

The 8-byte device id in the header is `device.hashid` from `/proc/ubnthal/system.info`.
It equals the `hash_id` the AP reports in its inform, which the controller stores on the
device doc (`device.hash_id` in Mongo). Both test APs' values matched the Mongo export.

`netconsole.host/port/status` (also 5514) are pushed too, but this firmware has no
netconsole module or script (nothing on the AP references it), so nothing arrives from it.

## Wire format (encrypted) [LIVE]

All integers big-endian.

| Offset | Len | Field | Value |
|---|---|---|---|
| 0 | 4 | magic | `0xABCDDCBA` |
| 4 | 1 | version | `0x01` |
| 5 | 4 | key/cipher id | `0x00000001` |
| 9 | 8 | device `hash_id` | raw bytes; lower-case hex of them = `device.hash_id` |
| 17 | 12 | GCM nonce | random per message (all 112 unique in the capture) |
| 29 | n | ciphertext | UTF-8 syslog line, same length as the plaintext |
| 29+n | 16 | GCM tag | |

- Cipher: AES-256-GCM, 128-bit tag, no padding.
- Key: `hex.DecodeString(device.syslog_key)` (64 hex chars → 32 bytes). Not `x_authkey`.
- AAD: the 29 header bytes (offsets 0 to 28).
- Fixed overhead: 45 bytes (29 header + 16 tag).

A receiver should check: length at least 29 + 16, the magic, `data[4]==1` and
`int(data[5:9])==1`; anything else is treated as plaintext. Then look the device up by
`hash_id` and drop messages from unknown hashes.

Go sketch:

```go
if len(b) < 29+16 || binary.BigEndian.Uint32(b) != 0xABCDDCBA || b[4] != 1 ||
    binary.BigEndian.Uint32(b[5:9]) != 1 {
    // plaintext path
}
hashID := hex.EncodeToString(b[9:17])
gcm, _ := cipher.NewGCM(aesBlock(syslogKeyFor(hashID)))
line, err := gcm.Open(nil, b[17:29], b[29:], b[:29])
```

**Device mapping:** use the `hash_id` in the header, not the source IP or port. The source
port changes often: 49 ports across 112 datagrams in the capture. (Inferred: with nothing
listening, `logread` gets `ECONNREFUSED` from ICMP port-unreachable, logs "Failed to send
log data to …", and reconnects on a new socket. The source port may stay stable once
something listens, but don't rely on it.) ap-coordinator-lite therefore needs `hash_id` on its
device record. It is in the Mongo import and in every inform.

## Plaintext line format [LIVE]

```
<PRI>Mmm dd hh:mm:ss HOST MAC,MODEL-VERSION: TAG[PID]: MESSAGE
```

- `PRI` = facility*8 + severity. Seen: `<14>` user.info (hostapd, stahtd, mcad),
  `<13>` user.notice, `<6>` kern.info, `<4>` kern.warning, `<86>` authpriv.info (dropbear).
- Timestamp: AP local time (the site's timezone), no year, day padded with a space
  (`Nov  5`). Stamp messages with the receive time and keep the AP's timestamp only as
  text.
- `HOST` is the `-h` hostname. `MAC,MODEL-VERSION` is the `-P` prefix followed by `:`.
- `TAG[PID]:` may be empty (one line was `…19419: : Binding to interface 'br0'`) or have no
  PID (`kernel:`).
- No trailing `\n` or NUL inside the encrypted payload.

Samples (client MACs redacted):

```
<14>Nov  5 13:40:14 U7Downstairs 942a6f0020aa,U7-Pro-Max-8.7.11+19419: stahtd[5841]: [STA-TRACKER].stahtd_dump_event(): {"op":"event","message_type":"STA_ASSOC_TRACKER","event_type":"dns timeout","mac":"<client>","vap":"wifi0ap1","assoc_status":"0","dns_timeouts": "2"}
<14>Nov  5 13:40:14 U7Upstairs 942a6f00102e,U7-Pro-Max-8.7.11+19419: mcad[5894]: wireless_agg_stats.log_sta_anomalies(): bssid=<bssid> radio=wifi1 vap=wifi1ap7 sta=<client> signal=-53 satisfaction_now=60 anomalies=dns_timeout
<14>Nov  5 13:40:17 U7Downstairs 942a6f0020aa,U7-Pro-Max-8.7.11+19419: hostapd[5850]: wifi0ap1: STA <client> WPA: UBNT_ROAM received: STA roamed to peer AP <bssid>
<6>Nov  5 13:40:35 U7Upstairs 942a6f00102e,U7-Pro-Max-8.7.11+19419: kernel: wlan: [0:I:ANY] [UNSPECIFIED] vap-1(wifi0ap1): [<client>]ieee80211_recv_asreq: deny assoc request, sta <client> not authenticated
<13>Nov  5 13:42:15 U7Upstairs 942a6f00102e,U7-Pro-Max-8.7.11+19419: hostapd[5881]: wifi0ap6: AP-STA-DISCONNECTED <client>
```

The `stahtd` `STA_ASSOC_TRACKER` lines carry JSON with association failure details
(`event_type` `failure`/`soft failure`/`dns timeout`, `wpa_auth_failures`, `assoc_delta`,
`auth_rssi`, `deauth_reason`, …). These would be the most useful lines to parse into
per-client events, for example for the experience score.

## Plaintext (unencrypted) datagrams (inferred)

Plaintext only arrives if `syslog.remote.encrypt` is turned off. A receiver should then map
the message to a device by source IP, or by the `MAC` token after `HOST`.

## What the UniFi controller does with them (not verified on the wire)

As far as we could tell, the UniFi Network Application only listens on 5514/udp when the
site's remote syslog setting points at "this controller", writes each message to a rolling
per-device text file under its data directory, and does not turn the lines into events.
So a deployment that never published 5514/udp to the controller lost nothing by not
receiving them.

## Volume (capture 2026-11-05 13:40 to 13:43, 2.7 min) [LIVE]

| AP | datagrams/min | Dominant source |
|---|---|---|
| AP 1 ("Upstairs") | ~32 | `kernel` wlan driver: 68 of 97 lines |
| AP 2 ("Downstairs") | ~5 | hostapd / stahtd / mcad |

- Datagram size 144 to 693 bytes (mean 260). The largest are `stahtd` JSON lines. Use a
  64 KiB read buffer anyway; a 4 KiB buffer could truncate silently.
- The Upstairs volume was almost entirely one 2.4 GHz client (`wifi0` = `ng`) stuck in an
  auth/assoc loop on the `wifi0ap*` VAPs: `recv auth frame`, `deny assoc request … not
  authenticated`, `sending DEAUTH … reason 9`, and per-VAP `discard assoc_req frame wrong
  bssid` (repeated for each 2.4 GHz VAP). 39 of 112 lines named that single client. No
  5/6 GHz driver chatter appeared in this window. The rate will swing with client behaviour.
- Bursts of up to 5 datagrams in the same millisecond. Plan for bursts, not a steady rate.

## ap-coordinator-lite receiver (2026-11-05)

`internal/syslogd`, on by default (`-syslog-listen :5514`, UDP; publish it from the container).

- Looks devices up by `hash_id` (imported device doc, else the last inform) and decrypts with
  their `syslog_key`; plaintext datagrams are accepted from known AP IPs. Unknown hashes and
  failed decrypts are counted (Settings, Logs, `/api/v1/status`), not stored.
- Stored in a **separate SQLite file**, `syslog.db` next to the main database (`-syslog-db`),
  table `logs(ts ms receive time, ap_mac, host, facility, severity, program, pid, client_mac,
  msg)`. `client_mac` is the first MAC in the message that isn't the site's own (BSSIDs share
  the APs' middle three octets, e.g. `2a:6f:00`). Written in one transaction per second.
- **Kept 14 days** by default; pruned hourly, with incremental vacuum so the file shrinks back. `-syslog-retention` changes it.
- It's a rolling debug window, so there's little point backing it up. Expect roughly 50k lines a day at
  the observed ~37 lines/minute, ~200 MB at steady state.
- UI: **Logs** page (same table component as Clients/Events: search, column filters, level
  and period options). API: `GET /api/v1/logs` (docs/api.md).
- Tests: round trip, tamper rejection, parsing, and all 112 captured datagrams
  (`TestLiveCapture`, which runs only if you put your own capture in `research/private/`,
  gitignored).
