# ap-coordinator-lite

A small, self-hosted controller for **Ubiquiti UniFi access points**, written as a
replacement for the UniFi Network Application on a home network. It is one static Go
binary with a SQLite database and a server-rendered web UI.

> **Experimental hobby project.** It manages two U7 Pro Max APs in one home, and that is
> all it has been verified on. It is not affiliated with or endorsed by Ubiquiti. Read
> [Status](#status) before pointing real hardware at it.

![Overview](docs/screenshots/overview.png)

## Why

**Memory.** On the same host, managing the same two APs:

| | Resident memory |
|---|---|
| UniFi Network Application (Java) + MongoDB | ~720 MB + ~130 MB ≈ **850 MB** |
| ap-coordinator-lite | **~20 MiB** |

That is about 40 times less. The container runs with a 256 MB limit and uses less than a
tenth of it. The binary is 15 MB, and the image (distroless) is under 30 MB.

**Simplicity.**

- One process and one SQLite file. No Java, no MongoDB, no JavaScript build step.
- About 12,000 lines of Go, with the protocol and config format written down in
  [`docs/`](docs/).
- Login is handled by your reverse proxy's forward-auth (any OIDC or SSO provider), so
  there are no local accounts.
- Every config it would push can be viewed first, line by line. Anything outside the
  verified feature set is refused rather than guessed.

## What it does

- **Speaks the inform protocol** that UniFi devices use to check in (TNBU header,
  AES-CBC/GCM, zlib/snappy), with three modes per AP:
  - **observe**: answer every check-in with "no change", so the AP keeps its config.
  - **proxy**: forward to your old controller while watching (for migrating).
  - **managed**: generate and push the AP's `system_cfg` when settings change.
- **Generates the AP config itself**: WLANs (WPA2/WPA3, 2.4/5/6 GHz, MLO, fast
  roaming), networks and VLANs, blocked clients, and locking a client to one AP. During
  development the output matched the original controller's line for line on real APs.
- **Imports an existing controller's configuration** from a `mongoexport`, keeping
  interface names and indices so the APs don't rename anything on takeover.
- **Scores Wi-Fi experience** per client, AP and site from signal, PHY rate, retries,
  drops, airtime and connection failures. The criteria are documented
  ([docs/experience-score.md](docs/experience-score.md)), not a black box.
- **Shows RF data**: channel utilisation by hour, spectrum surveys, neighbouring
  networks, and scheduled or on-demand quick scans.
- **Records events and logs**: associations, failures and DNS/DHCP timeouts, plus an
  encrypted remote-syslog receiver for the APs' own logs.
- **Watches AP memory**: warns when an AP's memory keeps climbing (a kernel leak was seen
  on this firmware). It can optionally reboot the AP in a quiet window, with guardrails.
- **Provides a read-only JSON API** with API keys ([docs/api.md](docs/api.md)).
- **Reads client names from a MikroTik router's DHCP leases**, read-only and optional
  ([docs/router.md](docs/router.md)).

| | |
|---|---|
| ![AP detail](docs/screenshots/device.png) | ![Clients](docs/screenshots/clients.png) |
| ![Client detail](docs/screenshots/client.png) | ![RF](docs/screenshots/rf.png) |

The screenshots come from the built-in demo (below): fictional APs, clients and networks.

## Status

| Area | State |
|---|---|
| Hardware | **U7 Pro Max only**, firmware 8.7.11, previously managed by UniFi Network Application 10.6.109. Other models are refused by the config generator until someone verifies them. |
| Observe / proxy / managed modes | Running the maintainer's two APs; both have been managed since 2026-11-05, so this is young software. |
| Config generation | Verified for the features that site uses. Others return "unsupported". |
| Device adoption (factory-reset APs) | **Built but untested**: flagged experimental in the code and UI, and off unless `-allow-adoption` is set. |
| Firmware upgrades, switches, gateways, guest portal, RADIUS | Not implemented. |

The intended way to migrate: import your old controller's config, run every AP in
**observe** mode, compare the previewed config with what the AP is running, then switch
**one** AP to managed during a quiet period before the rest. See
[docs/deploy.md](docs/deploy.md).

## Try it

The demo runs a simulated site in a throwaway database. It opens no inform, syslog or
router connections, so it never talks to real APs.

```sh
go run ./cmd/ap-coordinator-lite -demo
# open http://localhost:8081
```

The UI can take up to a minute to appear while the demo simulates a week of history.

Building (the Go version is pinned in `mise.toml`):

```sh
go test ./...
CGO_ENABLED=0 go build -o bin/ ./cmd/...
docker build -t ap-coordinator-lite .
```

Running for real: [docs/deploy.md](docs/deploy.md) has a compose file, reverse-proxy
labels and the first-run steps. To import an existing controller, see
[docs/existing-controller.md](docs/existing-controller.md).

## Documentation

| | |
|---|---|
| [docs/protocol.md](docs/protocol.md) | The inform protocol, as observed on the wire |
| [docs/system-cfg.md](docs/system-cfg.md) | The `system_cfg` format, key by key, and how it is generated |
| [docs/experience-score.md](docs/experience-score.md) | How scores are calculated |
| [docs/rf.md](docs/rf.md), [docs/syslog.md](docs/syslog.md), [docs/memory.md](docs/memory.md) | RF data, remote syslog, the memory watchdog |
| [docs/api.md](docs/api.md), [docs/router.md](docs/router.md) | The JSON API, MikroTik lease names |
| [docs/plan.md](docs/plan.md), [docs/notes.md](docs/notes.md) | Status and roadmap; dated log of findings and decisions |

## Contributing

Contributions are welcome, from people and from AI coding agents. Much of this project
was built by AI agents working with its maintainer, and [AGENTS.md](AGENTS.md) is written
for both.

The most useful contribution is **verification on hardware this project hasn't seen**:
another AP model, firmware version or feature. `TestReproducesOwnAP` in
`internal/cfggen` compares the generator with your own AP's `system.cfg`. Put your
captures in `research/private/`, which is gitignored and must never be committed.

Some ground rules:

- Never commit secrets: controller exports, AP configs, pcaps and keys stay out of git.
- Record the firmware and controller version every finding was verified against, and
  log non-obvious findings in `docs/notes.md`.
- When unsure, refuse rather than guess: a wrong config pushed to an AP is worse than no
  config.
- `go test ./...` must pass. If you change the generator on purpose, regenerate the
  golden files with `go test ./internal/cfggen -update` and review the diff.

Bug reports and "it works on my <model>" reports are welcome too.

## Licence and trademarks

Copyright the ap-coordinator-lite contributors. Licensed under the
**GNU Affero General Public License v3.0 or later** ([LICENSE](LICENSE)). If you run a
modified version as a network service, you must offer its users the source.

UniFi and Ubiquiti are trademarks of Ubiquiti Inc. They are used here only to say which
hardware this software works with. This project is independent and contains no Ubiquiti
code or firmware. It exists so that people can keep using hardware they own.
