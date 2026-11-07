# API (read-only, `/api/v1`)

Added 2026-11-05. For scripts, agents and future analytics. Everything is `GET` and returns
JSON; nothing in the API can change the APs or the configuration.

## Access

| Where | Auth | Use |
|---|---|---|
| `http://<controller>:8080/api/v1/` (LAN, the inform port) | API key only | scripts and agents on the LAN |
| `https://<ui-hostname>/api/v1/` (web UI, behind forward-auth) | API key, or the browser's SSO session | from a logged-in browser; scripts usually can't get past forward-auth |

- Keys are made and revoked on the **Settings** page. A key looks like `apc_` + 40
  characters, is shown once, and only its SHA-256 is stored (`api_keys` table). Every key is
  `read` scope; key creation and revocation go to the audit log.
- Send `Authorization: Bearer apc_...`. Missing/unknown/revoked key: `401`. Anything other
  than GET/HEAD: `405`.
- The LAN port is plain HTTP, so only use it on a LAN you trust. Turn it off with
  `-api-on-inform-port=false` (`APC_API_ON_INFORM_PORT=false`); `-api-lan-url` sets the
  address shown in Settings.
- Secret-looking fields (names matching `key|pass|secret|psk|token`) are replaced by
  `<redacted>` in every document the API returns (WLANs, device docs, informs).

## Parameters

- `since` / `until`: unix seconds (or ms), RFC 3339, or a duration back from now: `90m`,
  `24h`, `7d`.
- `limit` / `offset` for paging (events: default 500, max 10000; logs: default 1000, max
  20000). Lists return `{"total": N, ...}`.
- `order=asc` for oldest first (events, logs).

## Endpoints

| Endpoint | Returns |
|---|---|
| `/api/v1/` | this list |
| `/api/v1/status` | APs, client counts, syslog receiver and router sync status |
| `/api/v1/devices` | APs: mode, firmware, cfgversion and whether it is in sync, clients, score, radios |
| `/api/v1/devices/{mac}` | one AP plus its (redacted) device document; `?inform=1` adds the last full inform |
| `/api/v1/devices/{mac}/samples?since=` | per-minute AP and radio samples (CPU, memory, channel utilisation, …) |
| `/api/v1/clients?offline=hide\|1d\|7d\|30d\|all&blocked=show\|hide\|only&q=` | clients as on the Clients page (same defaults: offline hidden, blocked shown) |
| `/api/v1/clients/{mac}` | one client, with the score breakdown when online |
| `/api/v1/clients/{mac}/samples?since=&until=` | per-minute samples: signal, rates, retries, score |
| `/api/v1/events?since=&until=&type=&client=&ap=&essid=&q=` | connection events; `type`, `client` (MAC), `ap` (name), `essid` are exact matches |
| `/api/v1/logs?since=&until=&client=&host=&program=&ap=&min_level=0-7&q=` | AP syslog lines (`min_level=4` = warning and worse) |
| `/api/v1/wlans`, `/api/v1/networks` | configuration documents (redacted) |
| `/api/v1/router/leases` | the mirrored MikroTik DHCP leases |
| `/api/v1/audit?limit=` | who changed what in the UI |
| `/api/v1/memory` | AP memory watchdog: settings, and per AP memory %, growth since boot (%/day, MB/day), "memory high" state, why a reboot would or wouldn't happen now (docs/memory.md) |

## Examples

```
K=apc_...   # from Settings
curl -s -H "Authorization: Bearer $K" http://<controller>:8080/api/v1/status
curl -s -H "Authorization: Bearer $K" 'http://<controller>:8080/api/v1/events?since=7d&type=failure&limit=50'
curl -s -H "Authorization: Bearer $K" 'http://<controller>:8080/api/v1/logs?since=2h&client=aa:bb:cc:dd:ee:01'
```

Code: `internal/web/api.go`; tests in `internal/web/web_test.go`.
