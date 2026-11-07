# Status and roadmap

ap-coordinator-lite is a hobby project, **experimental**, and has been verified on one site
only: two **U7 Pro Max** APs on firmware **8.7.11.19419**, taken over from UniFi Network
Application **10.6.109** on 2026-11-05. Everything below "works" in that sense: verified there,
not tested elsewhere.

## Works (verified on that site)

| Area | Notes |
|---|---|
| Inform protocol | TNBU header, AES-CBC and AES-GCM, zlib and snappy; decoded live traffic (docs/protocol.md). |
| Proxy mode | Forwards informs to the old controller and relays its replies byte for byte while recording stats. For a side-by-side trial. |
| Observe mode | Answers every inform with "no change"; the AP keeps its config. |
| Managed mode | Generates `mgmt_cfg`, `system_cfg` and `blocked_sta` from imported settings and pushes them when they change. The generator reproduced both APs' running configs line for line before the first push (docs/system-cfg.md). |
| Import | From the old controller's Mongo export (docs/existing-controller.md). |
| Stats and UI | APs, clients, events, per-minute samples, WLAN settings, client block / lock-to-AP / names. |
| Experience score | Our own documented score per client, AP and site (docs/experience-score.md). |
| RF | Channel use, spectrum surveys, neighbours, on-demand and scheduled quick scans (docs/rf.md). |
| Syslog | Encrypted remote syslog receiver with a 14-day store (docs/syslog.md). |
| API | Read-only JSON API with keys (docs/api.md). |
| Demo mode | `-demo` runs two simulated APs and fictional clients in a throwaway database, for trying the UI; the README screenshots come from it. |
| Memory watchdog | Warn-only by default; reboot mode exists but hasn't rebooted a real AP yet (docs/memory.md). |

## Experimental or untested

- **Adoption** of new or factory-reset devices: built, never run against a real device. Off
  unless `-allow-adoption`.
- MikroTik DHCP lease names (docs/router.md): tested against a fake router only.
- The watchdog's reboot mode.

## Not supported

- Other AP models and firmware versions. They may well work in observe/proxy mode; managed mode
  refuses anything outside the verified configuration (`ErrUnsupported`) rather than guess.
- Config features the verified site didn't use: RADIUS/enterprise WLANs, guest portal,
  hotspot, mesh/wireless uplink, per-WLAN schedules, rate limiting, and more. Each needs a
  real AP config to verify against before it can be generated.
- Switches, gateways, UniFi OS, cloud access, the mobile app, firmware upgrades.

## Taking over an AP safely

The method that worked: import, run in observe (or proxy) mode, compare the generated config with
the AP's `/tmp/system.cfg`, then switch **one** AP to managed during a quiet period and leave the
other on observe. docs/deploy.md has the steps and the rollback.

## Ideas

- Verify more models and firmware: run `TestReproducesOwnAP` (internal/cfggen) against your
  own APs and report what differs. Keep the files themselves in the gitignored
  `research/private/`; they contain your passphrases.
- Latency in the experience score (`wifi_tx_latency_mov`), roaming quality.
- Spectrum and neighbour endpoints in the API.
- Firmware upgrade command (`upgrade`), once someone can test it safely.
