# MikroTik DHCP lease names

Added 2026-11-05. ap-coordinator-lite can read your main MikroTik router's DHCP server leases
every 5 minutes and use them for client names:

- **Name** column: the alias set in ap-coordinator-lite, else the lease **comment**, else the
  hostname.
- Extra columns **Router comment** and **Router hostname** (off by default; Columns menu), the
  client page, events (client name), and `GET /api/v1/router/leases`.

It is optional and off unless `-router-addr` is set.

## How it reads the router

The RouterOS API protocol (TCP 8728, or API-SSL 8729), `internal/routeros`. It only ever sends
`/login` and `/ip/dhcp-server/lease/print` with a property list (`mac-address`, `address`,
`active-address`, `host-name`, `comment`, `status`, `dynamic`, `disabled`). Each sync replaces
the `router_leases` table. It supports RouterOS 6.43+ and 7 (plain login, with the old MD5
challenge as a fallback). Tested against a fake router in `routeros_test.go`; **not yet verified
against a real router**, so reports are welcome.

## Setup

Nothing here writes to the router, but give it a login that can't write anyway.

1. On the router, create a group with only `read` and `api`, and a user that may only log in
   from the host running ap-coordinator-lite (`192.168.88.10` below; the router is
   `192.168.88.1`, MikroTik's default):

   ```
   /user group add name=apc-ro policy=read,api,!write,!policy,!local,!telnet,!ssh,!ftp,!reboot,!test,!winbox,!password,!web,!sniff,!sensitive,!romon,!rest-api
   /user add name=ap-coordinator-lite group=apc-ro address=192.168.88.10/32 password="<a long random password>"
   ```

   `!sensitive` keeps secrets (e.g. PPP or wireless keys) out of anything this user can read.

2. The `api` service must be enabled. Check with `/ip service print`. If it is disabled, enable
   it for that host only: `/ip service set api disabled=no address=192.168.88.10/32`. If other
   things already use the API, extend its address list rather than replacing it. For TLS, use
   `api-ssl` (needs a certificate on the router) and `-router-tls`.

3. Start ap-coordinator-lite with the router settings, e.g. in the container environment:

   ```
   APC_ROUTER_ADDR=192.168.88.1:8728
   APC_ROUTER_USER=ap-coordinator-lite
   APC_ROUTER_PASSWORD=<the password>
   ```

   The Settings page shows the last sync, the lease count, or the router's error. If the
   container's traffic is NATed (e.g. Docker swarm egress), the router sees the host's address,
   so that's the address to allow.

Flags: `-router-addr`, `-router-user`, `-router-password`, `-router-tls`,
`-router-verify-tls` (RouterOS certificates are usually self-signed, so off by default),
`-router-interval` (default 5m). Environment: `APC_ROUTER_ADDR`, `APC_ROUTER_USER`,
`APC_ROUTER_PASSWORD`, `APC_ROUTER_TLS`, `APC_ROUTER_VERIFY_TLS`, `APC_ROUTER_INTERVAL`.
