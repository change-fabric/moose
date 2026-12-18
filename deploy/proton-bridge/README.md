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

`restart: unless-stopped` brings the gateway container back after a reboot once
Docker starts, so the container needs no launchd job. Bridge itself does: see
"Bridge launch agent" below. No ports are published.

## Bridge launch agent (Mac Mini)

Inventory of the working setup (names only, no secrets):

- Binary: `/Applications/Proton Mail Bridge.app/Contents/MacOS/bridge`.
- Launcher agent in `~/Library/LaunchAgents/`: ProgramArguments are the binary
  and `--noninteractive`; `KeepAlive` true, `RunAtLoad` true,
  `ThrottleInterval` 10; stdout and stderr to `/tmp/proton-bridge.out.log` and
  `/tmp/proton-bridge.err.log`. The template matches it key for key; only the
  label is a placeholder.
- Bridge's own autostart agent, `Proton Mail Bridge.plist`, runs a different
  binary name with `--no-window` and `RunAtLoad`. It must not coexist with the
  launcher: two launchers race for Bridge's single instance lock.
- Prerequisites by name: a Proton account signed in to Bridge (its credentials
  live in the login keychain), and the gateway env names in
  `proton.env.example` (Bridge login names stay with moose-email, not the
  gateway).

Install: `MOOSE_BRIDGE_LABEL=com.yourorg.proton-bridge deploy/proton-bridge/launchd/install.sh`.
It renders `launchd/com.example.proton-bridge.plist.tmpl` into
`~/Library/LaunchAgents/`, bootstraps it into `gui/$(id -u)`, and is safe to
rerun. It warns if Bridge's own autostart plist is present; turn Bridge's
autostart off and remove that plist.

Operating notes:

- A LaunchAgent starts only after a GUI login. The Mini needs auto-login for
  its user and an unlocked login keychain, or Bridge cannot read its stored
  login and stays signed out.
- Logs are under `/tmp` and a reboot clears them.
- The reaper keep-list, `~/.config/reaper/keep.txt`, must list the Bridge
  entries (its bundle id or app name) so the reaper never quits Bridge.
- The `mini-reaper` agent stays unloaded (`launchctl print` of it must fail).
- Reboot test (owner follow-up): reboot the Mini, wait for auto-login, then
  check `launchctl print gui/$(id -u)/<label>` shows `state = running`,
  `/tmp/proton-bridge.err.log` has no keychain error, and the gateway
  `/healthz` `bridge_state` is reachable.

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
