# Deployment

ap-coordinator-lite is one static binary with a SQLite database. The usual way to run it is the
container image from the `Dockerfile`. This guide assumes Docker (compose or swarm) and Traefik
with a forward-auth SSO middleware; any reverse proxy that can authenticate users and set
headers works the same way.

Resource use is small: on the reference site (2 APs, ~20 clients) the container sits at about
**20 MiB RSS** and ~2% of one core. A 256 MB memory limit is generous.

## Shape

```
APs ──inform :8080/tcp (published)──► ap-coordinator-lite ──(optional) proxy──► old UniFi controller :8080
APs ──syslog :5514/udp (published)──►        │
Browser ─► reverse proxy [SSO, secret header] ─► :8081 web UI (not published)
```

- **8080/tcp**: the inform endpoint the APs talk to, plus the read-only API with key auth
  (docs/api.md). It must be reachable from the APs at the URL they inform to. Taking over the
  old controller's IP and port means the APs' inform URL doesn't change.
- **8081/tcp**: the web UI. It has **no login of its own**: it trusts `Remote-User` /
  `Remote-Groups` headers from the reverse proxy, and requires a shared secret header
  (`X-AP-Coordinator-Proxy` by default) that only the proxy adds, so nothing else that can
  reach the port can forge the user headers. Never publish 8081 directly.
- **5514/udp** (optional): the APs' encrypted remote syslog (docs/syslog.md).
- One replica only (SQLite). Use stop-first updates.

## 1. Build the image

```
docker build -t ap-coordinator-lite:$(git rev-parse --short HEAD) .
```

The image is distroless and runs as `nonroot` (uid 65532). A named Docker volume works as it
is. A bind-mounted directory must be writable by that uid, which is what the examples here
use: `mkdir -p data && sudo chown 65532 data && chmod 700 data`. The database holds WLAN
passphrases and AP keys, so keep it private.

## 2. Import from the old controller

See docs/existing-controller.md for the export. Then:

```
docker run --rm -v "$PWD/data:/data" ap-coordinator-lite:<tag> -db /data/ap-coordinator-lite.db -import /data/import
```

Imported devices start in **proxy** mode: informs go to `-upstream` if it is set and
reachable, otherwise ap-coordinator-lite answers "no change" itself, which leaves the AP's
config untouched (like observe). Importing again refreshes the configuration and keeps each
device's mode.

## 3. Run it

`compose.yml`:

```yaml
services:
  ap-coordinator-lite:
    image: ap-coordinator-lite:<tag>
    restart: unless-stopped
    environment:
      TZ: Europe/London                  # your timezone: scan slots, watchdog window, charts
      APC_PROXY_SECRET: ${APC_PROXY_SECRET:?set in .env}   # e.g. openssl rand -hex 32
      APC_ALLOWED_GROUPS: admins         # Remote-Groups allowed into the UI (default "admins")
      APC_API_LAN_URL: http://192.168.1.10:8080/api/v1/    # shown on the Settings page
      # APC_UPSTREAM: http://old-controller:8080/inform    # proxy mode during a trial
      # APC_ALLOW_MANAGED: "true"        # safety catch: needed before any AP can be managed
    volumes:
      - ./data:/data
    ports:
      - "8080:8080/tcp"
      - "5514:5514/udp"
    networks: [proxy]
    mem_limit: 256m
    labels:
      traefik.enable: "true"
      traefik.http.routers.apc.rule: Host(`wifi.example.org`)
      traefik.http.routers.apc.entrypoints: websecure
      traefik.http.routers.apc.tls: "true"
      traefik.http.routers.apc.middlewares: sso@file,apc-secret
      traefik.http.middlewares.apc-secret.headers.customrequestheaders.X-AP-Coordinator-Proxy: ${APC_PROXY_SECRET}
      traefik.http.services.apc.loadbalancer.server.port: "8081"
networks:
  proxy: { external: true }
```

- `sso@file` stands for your forward-auth middleware (Authelia, Authentik, tinyauth,
  oauth2-proxy, …). It must set `Remote-User` and `Remote-Groups` and strip client-supplied
  copies of them.
- Every flag has an environment variable: `APC_` + the flag name upper-cased with dashes as
  underscores (`-allow-managed` → `APC_ALLOW_MANAGED`). `ap-coordinator-lite -h` lists them.
- Docker's userland proxy can hide the APs' source addresses; that's fine, because devices are
  identified by MAC and syslog by `hash_id`, not by IP.
- The image has a healthcheck (`-healthcheck http://127.0.0.1:8080/healthz`).

For local development without a proxy: `go run ./cmd/ap-coordinator-lite -dev-user me` and
open http://localhost:8081 (no secret: never expose this).

## 4. Point the APs at it

If ap-coordinator-lite took over the old controller's address and port, nothing changes on
the APs. Otherwise SSH to each AP (credentials in the old controller's setting `mgmt`) and run
`set-inform http://<host>:8080/inform`; or set the inform URL in the old controller first.

## 5. Take over carefully

1. Leave every AP in **observe** (or **proxy**) mode for a while. Check the overview, clients
   and events look right.
2. On an AP's page, open "View the config ap-coordinator-lite would push" and compare it with
   the AP's `/tmp/system.cfg` (over SSH). It should match line for line apart from the
   differences docs/system-cfg.md lists. If the page shows `unsupported`, your site uses
   something that hasn't been verified: stop here and open an issue.
3. Save the AP's `/tmp/system.cfg` and `/etc/persistent/cfg/mgmt` as rollback material.
4. Set `APC_ALLOW_MANAGED=true`, restart, and switch **one** AP to **managed** during a quiet
   period, leaving the others on observe. Its next inform gets the config; check the AP's
   `/tmp/system.cfg` and that clients reassociate.
5. Make one harmless change (e.g. the LED), check it applies, revert it.
6. After a few days, manage the rest. Any change to WLANs, settings or a client's block/lock
   then goes to every managed AP.

## Backups

Everything worth keeping is in `ap-coordinator-lite.db`. Back it up with SQLite's online
backup while the container runs:

```
sqlite3 data/ap-coordinator-lite.db ".backup '/backups/apc-$(date +%F).db'"
```

`syslog.db` is a rolling 14-day debug window and needn't be backed up.

## Rollback

- To the previous behaviour on one AP: set it to **observe**; it keeps its current config.
- Back to the UniFi controller: stop ap-coordinator-lite, give the old controller its inform
  port back and start it. The APs report cfgversions it didn't issue, so it re-provisions its
  own config on their next inform.
- If an AP stops informing altogether: SSH in and `set-inform http://<controller>:8080/inform`;
  as a last resort, factory-reset it and adopt it with the old controller.
