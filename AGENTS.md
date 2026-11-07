# ap-coordinator-lite: guide for contributors and AI agents

A small controller for Ubiquiti UniFi access points: one static Go binary, SQLite, a
server-rendered UI behind a reverse proxy's forward-auth. It replaces the UniFi Network
Application for small sites. It is experimental and has been verified only on U7 Pro Max
APs (firmware 8.7.11). See README.md for the overview.

AI-assisted contributions are welcome. This file is written so that an agent can start
working without further briefing; humans should read it too.

## Read first

| File | What it holds |
|---|---|
| `docs/notes.md` | **Project memory.** Dated log of decisions and findings. Append to it; never rewrite history. |
| `docs/plan.md` | Status: what works, what's experimental, what's unsupported, ideas. |
| `docs/protocol.md` | The inform wire protocol as observed on the wire. |
| `docs/system-cfg.md` | The `system_cfg` format, key by key, and how `internal/cfggen` generates it. |
| `docs/existing-controller.md` | Importing from an existing UniFi Network Application (Mongo collections). |
| `docs/experience-score.md` | How client/AP/site experience scores are calculated. |
| `docs/syslog.md` | The APs' encrypted remote syslog (UDP 5514) and the receiver. |
| `docs/rf.md` | Channel utilisation, spectrum surveys, neighbours, quick scans. |
| `docs/memory.md` | The AP memory watchdog (warn / optional reboot) and why it exists. |
| `docs/api.md` | The read-only JSON API and its keys. |
| `docs/router.md` | Optional MikroTik DHCP lease names (read-only). |
| `docs/deploy.md` | Deployment, first run, migration, backups, rollback. |

## Rules

- **Record what you learn in the repo.** Every non-obvious finding or decision goes in
  `docs/notes.md` (dated) or the relevant doc, in the same change as the code. Note the
  AP model, firmware and controller version it was verified against.
- **Never commit secrets or site data.** Controller exports, AP config files, pcaps,
  keys, real MACs, SSIDs and addresses belong in `research/private/` (gitignored). Docs
  and tests use fake values (`02:…` MACs, `192.168.1.x`, `HomeNet`) or `<redacted>`.
  SSIDs together with BSSIDs can locate a home through public Wi-Fi databases, so treat
  them as personal data.
- **Refuse rather than guess.** The generator returns `ErrUnsupported` for anything not
  verified on real hardware. Pushing a wrong config to an AP is worse than pushing none.
  Adding support means verifying against a real AP's `/tmp/system.cfg`
  (`TestReproducesOwnAP`).
- **Changes to live APs are the operator's call.** Tools and agents must not push
  configs, reboot APs or change inform URLs on someone's network unless that person asks.
  For risky changes, try **one** AP first (others in observe) during a quiet period.
- **Device adoption is experimental and untested.** Keep it clearly flagged as such in
  code and UI until someone verifies it on a factory-reset AP.
- **Interoperability, not copying.** Describe the protocol and config format as observed
  on the wire and on the AP. Don't add code, text or binaries taken from Ubiquiti
  software.

## Layout

```
cmd/ap-coordinator-lite/  the server (inform :8080, web UI :8081); -import loads a mongoexport; -demo runs a simulated site
cmd/informdump/           decodes inform traffic from a pcap (research tool)
internal/inform/          wire codec (TNBU header, AES-CBC/GCM, zlib/snappy)
internal/controller/      /inform handler: proxy/observe/managed modes, cfgversion, ingestion, adoption, scans, memory watchdog
internal/cfggen/          system_cfg/mgmt_cfg generator (docs/system-cfg.md); golden tests in testdata/golden
internal/demo/            simulated APs and clients for -demo; site/ is an anonymised controller export
internal/score/           experience score (docs/experience-score.md)
internal/store/           SQLite (UniFi-named JSON docs for config, columns for time series)
internal/importer/        import from an existing controller's Mongo export
internal/syslogd/         AP remote syslog receiver (AES-GCM) and its store (syslog.db)
internal/routeros/        read-only RouterOS API client for DHCP lease names
internal/web/             server-rendered UI behind forward-auth; table component; /api/v1
research/private/         gitignored: your own exports, AP files, pcaps, keys
```

## Build and test

```
mise install            # Go version pinned in mise.toml
go test ./...
go build -o bin/ ./cmd/...
go run ./cmd/ap-coordinator-lite -demo    # UI on :8081 with fictional data
```

If you change the generator on purpose, run `go test ./internal/cfggen -update` and
review the golden diff in the same change. Screenshots in `docs/screenshots/` are taken
from `-demo`.
