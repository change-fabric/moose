# moose-gateway (Mac Mini, beside Proton Mail Bridge)

The gateway joins the tailnet as `tag:proton-bridge` and exposes only TCP 1143
(IMAP) and 1025 (SMTP). Only peers tagged `tag:moose-lambda` get through; each
connection is forwarded to Bridge on the Mini. Bridge's own store is the only
copy of the mail. The gateway keeps none, holds no Bridge login (moose-email
still sends it) and logs no content.

## Run (the owner installs and loads it)

1. Paste the two grants from `deploy/tailscale/acl-snippet.hujson` into the
   tailnet policy.
2. Make a single-use auth key tagged `tag:proton-bridge` and save it as
   `deploy/proton-bridge/secrets/ts-authkey`. Nothing goes in the Keychain.
3. Copy `proton.env.example` to `proton.env`. Leave the host blank to use
   `host.docker.internal`; set the ports only if Bridge uses others.
4. `docker compose -f deploy/proton-bridge/compose.yaml up -d --build`
5. Check: `docker compose -f deploy/proton-bridge/compose.yaml ps` shows the
   container healthy (its healthcheck runs `/moose-gateway -healthcheck`
   against the loopback status endpoint). `bridge_state` in that endpoint's
   `/healthz` body says whether Bridge is reachable. Sign in to Bridge on the
   Mini first.

`restart: unless-stopped` brings it back after a reboot once Docker starts; no
launchd job is needed. No ports are published.

## Owner runbook

1. Confirm the node joined: `tailscale status` (on any tailnet device) lists
   the gateway hostname with `tag:proton-bridge`. Expected: online.
2. Check Bridge state: `docker compose -f deploy/proton-bridge/compose.yaml ps`
   shows `healthy`; `docker compose -f deploy/proton-bridge/compose.yaml logs --tail 50 moose-gateway`
   shows `moose-gateway serving` and no `peer refused` for the Lambda tag.
   A signed-out or syncing Bridge keeps the container healthy and clients see
   the matching `* BYE` text.
3. Rollback: `docker compose -f deploy/proton-bridge/compose.yaml down`, then
   remove the `tag:moose-lambda` to `tag:proton-bridge` grant (and the two tag
   owners) from the tailnet policy, and delete the stale node in the admin
   console.

## Settings

`MOOSE_GATEWAY_MAX_IMAP` (3), `MOOSE_GATEWAY_MAX_SMTP` (2),
`MOOSE_GATEWAY_IDLE` (5m; an IMAP IDLE older than this is cut),
`MOOSE_GATEWAY_TOTAL` (30m), `MOOSE_GATEWAY_HOSTNAME` (moose-gateway),
`MOOSE_GATEWAY_STATUS_ADDR` (loopback only, 127.0.0.1:8080).

Refusals reach the client as `* BYE moose-gateway: ...` (IMAP) or
`421 4.3.2 moose-gateway: ...` (SMTP): busy, Bridge down, signed out, syncing.
The signed-out and syncing phrases are unverified against a real Bridge.
