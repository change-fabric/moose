<p align="center"><img src="docs/hero.gif" width="480" alt="moose: a lilac crayon scribble draws in and settles on the moose logo"></p>

# moose

[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)

Moose is an open source, self-hostable framework for federated data access. It gives coding agents such as Claude Code, opencode, and Pi read access to your data where it already lives, through pluggable connectors, an MCP server, a REST API with personal access tokens, and a local CLI, reachable only inside your Tailscale tailnet. Content passes through on request; moose keeps no copy. Google Drive is the first connector.

Status: pre-alpha. Nothing here is production ready.

## Deployment targets

- AWS (Terraform)
- Self-hosted Mac Mini (Docker Compose)

## Overview

moose is a Go service with three surfaces over one core:

- An MCP server over streamable HTTP at `/mcp`.
- A REST API at `/v1/...`, authenticated with personal access tokens that are cross-checked against the caller's tailnet identity.
- A `moose` CLI that calls the REST API (used by Pi, which has no native MCP).

Content is pass-through: every search and fetch goes live to the source, and moose can see exactly what has been shared with its Google service account. Nothing is cached or indexed.

### Redaction presets

moose-drive rewrites document content and snippets before returning them. `drive.redaction.patterns` takes Go regexps; `drive.redaction.presets` adds vetted sets, applied before the patterns. Every match becomes `[REDACTED]`, the same marker the patterns use. The default is no presets. An unknown preset name fails startup.

```yaml
drive:
  redaction:
    presets: [email, phone, us_ssn, credit_card]
```

- `email`: `name@domain.tld`. Misses obfuscated forms (`name at domain`).
- `phone`: NANP with separators (`(212) 555-0123`, `212.555.0123`, `+1 212 555 0123`) and contiguous E.164 (`+442079460958`). Tuned for precision: it misses bare 10-digit runs, spaced international numbers, extensions and vanity letters.
- `us_ssn`: dashed `123-45-6789` only, skipping never-issued ranges (000, 666, 9xx). Undashed SSNs are missed.
- `credit_card`: one contiguous run of 13 to 19 digits, or the grouped shapes 4-4-4-4 (plus an optional group of 1 to 3), 4-6-5 and 4-6-4 joined by single spaces or dashes, redacted only when they pass Luhn, so most order numbers stay readable. Overlapping matches are redacted as one span. A digit group with a letter glued to it is never part of a match. Other groupings are missed.

Presets are pattern matching, not detection. They miss PII in forms they do not expect and can redact a look-alike number; treat them as reducing exposure, not as a guarantee. Email and calendar content is not redacted.

## Development

Go runs only through `./scripts/go` (the `golang` Docker image); see [`AGENTS.md`](AGENTS.md).

```sh
./scripts/go test ./...
make build test vet        # Makefile recipes use $(GO), default ./scripts/go
make license-check         # every dependency must be MIT-compatible
```

The web app in `web/` (React, TypeScript, Vite) runs only through `./scripts/node` (a pinned `node` image). It is built at build time and committed under `internal/webui/app`, which the Go binaries embed; nothing runs Node in production. After changing `web/`, run `make web-build` and commit the output, since `make web-drift` (and CI) fails on any difference:

```sh
make web-install web-typecheck web-test   # npm ci, tsc, vitest
make web-build web-drift web-size         # rebuild, fail on any diff under internal/webui/app, initial JS gzip under 100 KB
make web-prev                             # at release prep: copy the last released bundle into app/prev
```

Run a local dev hub on plain HTTP with a fixed identity (refused when `MOOSE_ENV=prod`), then get a first token with the CLI. `MOOSE_CREDENTIALS` keeps the CLI's credentials in the mounted repo, since each `./scripts/go` run is a fresh container:

```sh
MOOSE_ENV=dev MOOSE_LISTEN=127.0.0.1:8787 MOOSE_DEV_IDENTITY=me@example.com \
  MOOSE_BOOTSTRAP_ADMIN=me@example.com ./scripts/go run ./cmd/moose-drive
export MOOSE_CREDENTIALS=/src/dist/dev-credentials.json
./scripts/go run ./cmd/moose token bootstrap --url http://127.0.0.1:8787 --name dev
./scripts/go run ./cmd/moose whoami
```

The REST API is described in [`api/openapi.yaml`](api/openapi.yaml). CLI exit codes: 0 ok, 1 usage, 2 auth (401/403), 3 not found, 4 upstream or server error.

## Package map

Drive-specific code lives under `internal/drive`; shared packages stay at the top of `internal`.

| Package | Role |
| --- | --- |
| `internal/drive/connectors` | Connector interface, the Google Drive connector (`gdrive`), and a fake for tests |
| `internal/drive/core` | Drive service layer over connectors |
| `internal/drive/mcp` | Drive MCP server and tools |
| `internal/drive/api` | Drive REST API router |
| `internal/server` | Auth and audit around a connector's mounts |
| `internal/mcpkit` | Shared MCP server construction, tool annotations, untrusted-content wrapper |
| `internal/email/provider` | Provider-neutral mailbox interface, search `Query`, `Capabilities` |
| `internal/email/gmail` | Gmail provider: query compiler and REST client |
| `internal/email/graph` | Microsoft Graph provider, read side only (mailboxes, search, message, thread, attachments); reachable through the Microsoft connect route only when `email.microsoft.enabled` is true (false in prod) and read-only until drafts and send land |
| `internal/graphapi` | Shared Graph HTTP core: base URL, bearer auth, ImmutableId Prefer header, error and Retry-After mapping |
| `internal/email/fake` | In-memory provider for tests |
| `internal/calendar/provider` | Provider-neutral calendar interface and types: events, IANA-zoned times, the constrained recurrence subset, version-conditional writes, `ErrUnsupportedHere`; `providertest` is the read and write conformance suite |
| `internal/calendar/fake` | In-memory calendar for tests: recurring series with per-occurrence overrides, event versions, create dedupe key, free/busy, RSVP, recorded notifications |
| `internal/calendar/google`, `internal/calendar/graph` | The read side of the calendar providers: Google Calendar v3 over `net/http` (`singleEvents`, free/busy) and Microsoft Graph over `internal/graphapi` (`calendarView`, `getSchedule`, recurrence read to the neutral subset or an opaque native rule). Each runs the shared read conformance suite against a stub server over the fake. Writes come later; Microsoft stays behind `email.microsoft.enabled` |
| `internal/calendar/tools` | The `moose-calendar` tools (reads, self-only writes and RSVP; changes to events with attendees go through `calendar_account_enable_invites` and a passkey approval, `calendar_invite_status` tracks them, and `email.calendar.invite.live` stays false until the acceptance run): `calendar_list_accounts`, `calendar_list_calendars`, `calendar_list_events`, `calendar_get_event`, `calendar_free_busy` (a personal Microsoft account answers for its own calendar only and reports `degraded: own_calendar_only`) and `calendar_find_meeting_times` (ranked slots over the merged free/busy of the accounts and the listed people). Event text is wrapped as untrusted, with organizer trust from the contacts store mail uses |
| `cmd/moose-calendar` | The calendar MCP server at `/calendar/mcp` (Lambda or local); it verifies tokens issued by moose-email's authorization server for the calendar audience and shares its account store |
| `internal/accounts/store` | Email store: accounts, OAuth state, approvals, send ledger, per-account contacts, audit. Business rules once on a small `Backend`; `dynamo` and `sqlite` backends, `storetest` conformance suites |
| `internal/accounts/envelope` | KMS envelope sealing (encryption context `{owner, account_id}`) with a local dev-key mode |
| `internal/accounts/oauthwire` | Reading the OAuth client credentials (Secrets Manager or dev config) that both MCP servers share |
| `internal/accounts/connect` | The `/connect` page: OAuth web flow through a provider `Adapter` registry (Google, and Microsoft when enabled), account rows, send enable and disable, the per-account Grant calendar incremental consent (bound to the account, provider and service; the returned identity must equal the account's), and the per-account signature: plain text up to 1000 characters, set only by the owner on this page (no MCP tool reads or writes it). `mailmsg.WithSignature` appends it after an RFC 3676 `-- ` line, HTML-escaped in an HTML part, when `email_create_draft`, `email_update_draft` or a draft-less send builds the message, so the approval page and the sent-bytes check cover it |
| `internal/accounts/scopes` | The permissions each service (mail, calendar) needs from each provider, and which of them an account holds |
| `internal/accounts/accountprov` | Builds a provider client for a stored account: unseals the credential and refreshes tokens |
| `internal/accounts/fanout` | Account reference resolver (`Resolve`) and the bounded multi-account fan-out with signed paging cursors |
| `internal/oauthas` | Hand-rolled OAuth 2.1 authorization server for the public MCP resources (`/email/mcp`, and `/calendar/mcp` while `email.calendar.enabled`): DCR, authorization code with PKCE S256, opaque tokens, rotating refresh. Grants and tokens are bound to one resource (RFC 8707) and a token for one is rejected on the other. Login is a passkey sign-in on a phone (QR interstitial); each resource sits behind `auth.RequireBearerToken` (`Verifier` lets another server do the same from the shared store) |
| `internal/accounts/logo` | Redraws an uploaded account logo as a small opaque PNG |
| `internal/accounts/palette` | The 12 curated account colours (every pair at CIE76 deltaE 20 or more under protan, deutan and tritan) |
| `internal/htmltext` | HTML to plain text for message bodies |
| `internal/approver/api` | moose-approver service API: HMAC-signed create (idempotent by key), status, consume; payload and preview types; the client moose-email uses |
| `internal/approver/receipt` | KMS P-256 approval receipts and `Verify(pubkey, receipt, want)` |
| `internal/approver/webauthn` | Passkey ceremonies: user verification required, single-use challenges bound to request and payload digest, hashed enrollment tokens; `webauthntest` is a virtual authenticator |
| `internal/approver/store` | Approval requests, sealed previews (deleted on deny, expiry and consume), challenges, credentials |
| `internal/approver/pages` | Server-rendered approval pages: FROM banner with look-alike warning, batch approval, queue, enrollment |
| `internal/bootstrap`, `internal/config` | Startup wiring, configuration |
| `internal/auth`, `internal/store`, `internal/audit` | Identity and tokens, storage backends, audit log |
| `internal/cli` | The `moose` CLI |
| `internal/redact` | Redaction of returned Drive content: `redaction.patterns` and opt-in presets |

## Mac Mini

Docker Compose plus the Makefile; no Terraform and no published ports. `moose-drive` joins the tailnet with tsnet as node `moose` and serves `https://moose.<tailnet>.ts.net`.

1. Create a GCP project, enable the Drive API, and create a service account. Download its JSON key to `~/.config/moose/secrets/gdrive-sa.json`.
2. Share the Drive folders moose should see with the service account's email. That sharing is the only access control on content.
3. Paste [`deploy/tailscale/acl-snippet.hujson`](deploy/tailscale/acl-snippet.hujson) into the tailnet policy file, then create an auth key: not reusable, pre-authorized, tag `tag:moose-hub`.
4. Copy [`deploy/compose/.env.example`](deploy/compose/.env.example) to `~/.config/moose/secrets/.env.compose` and fill in `TS_AUTHKEY` and `MOOSE_BOOTSTRAP_ADMIN` (your tailnet login).
5. Copy [`moose.example.yaml`](moose.example.yaml) to `deploy/compose/moose.yaml` and set `env: prod` and `tailnet`.
6. Link the secrets and start the hub:

   ```sh
   make link-secrets   # idempotent; symlinks .env and secrets/gdrive-sa.json; set SECRETS_DIR to use another folder
   make up && make ps
   make logs
   ```

7. From another tailnet device, check `curl -fsS https://moose.<tailnet>.ts.net/healthz`, then mint the first token with `moose token bootstrap --url https://moose.<tailnet>.ts.net --name laptop`.

tsnet state lives in the `moose-data` volume, so only the first boot needs the auth key. `make down` stops the hub and keeps the volume.

## AWS

Terraform root in [`deploy/terraform/drive`](deploy/terraform/drive): a Go Lambda (`provided.al2023`, arm64, outside any VPC) behind a private REST API Gateway that accepts traffic only from one execute-api VPC endpoint, DynamoDB on demand, Secrets Manager, and a t4g.nano relay EC2. The relay runs Tailscale as a subnet router (`tag:moose-relay`) and `tailscale serve` in front of `moose-relay-proxy`, which forwards to the API with a shared secret. The Lambda trusts the `Tailscale-User-Login` header only alongside that secret. Clients use the same `https://moose.<tailnet>.ts.net/mcp` URL as on the Mac Mini (set `relay_hostname = "moose-aws"` if both run in one tailnet).

1. Create an S3 bucket for state, copy `backend.tf.example` to `backend.tf` (gitignored), and set the bucket name. Copy `env/dev.tfvars.example` to `env/dev.tfvars` and set `tailnet` and `bootstrap_admin`.
2. Paste the ACL snippet (step 3 of the Mac Mini section), including `tagOwners` for `tag:moose-relay`. Export Tailscale API credentials as `TAILSCALE_OAUTH_CLIENT_ID` and `TAILSCALE_OAUTH_CLIENT_SECRET` (or `TAILSCALE_API_KEY`), plus your AWS credentials.
3. Build the artifacts and apply. The bundled Lambda config is [`deploy/lambda/moose.yaml`](deploy/lambda/moose.yaml).

   ```sh
   make lambda-drive relay-proxy
   terraform -chdir=deploy/terraform/drive init
   make tf-plan
   terraform -chdir=deploy/terraform/drive apply -var-file=env/dev.tfvars
   ```

4. Put the secret values. Terraform creates only the empty secrets, so key material never enters state:

   ```sh
   aws secretsmanager put-secret-value --secret-id moose/dev/gdrive-sa-key --secret-string file://$HOME/.config/moose/secrets/gdrive-sa.json
   aws secretsmanager put-secret-value --secret-id moose/dev/relay-secret --secret-string "$(openssl rand -base64 48)"
   ```

   The relay proxy service retries every 30 seconds until the relay secret exists. The Lambda reads both secrets at cold start: until the relay secret exists its init fails and is retried on the next request, but a warm instance keeps a missing Drive key until it is recycled (`aws lambda update-function-configuration --function-name moose-dev --description reload` forces that).
5. If the apply timed out waiting for the relay to join the tailnet, run `apply` again; the second run approves the VPC route.
6. From a tailnet device, mint the first token with `moose token bootstrap --url https://moose.<tailnet>.ts.net --name laptop`, then check `curl -fsS -H "Authorization: Bearer $MOOSE_PAT" https://moose.<tailnet>.ts.net/v1/whoami`.

Idle cost is roughly $11-12 a month: the relay about $3, one-AZ interface endpoint about $7-8, secrets $0.80; Lambda, API Gateway, and DynamoDB are near zero at pre-alpha volume. The one-hour Tailscale auth key is stored in Terraform state, so keep the state bucket private.

### moose-email and moose-calendar on AWS

Terraform root in [`deploy/terraform/email`](deploy/terraform/email). The full runbook is [`docs/email-tenant.md`](docs/email-tenant.md).

## Clients

Every client needs a PAT (`moose token create --name <laptop>`) and must be on the tailnet. Export it as `MOOSE_PAT`.

### Claude Code

```sh
claude mcp add --transport http moose https://moose.<tailnet>.ts.net/mcp \
  --header "Authorization: Bearer $MOOSE_PAT"
claude mcp list   # moose should show as connected
```

Then ask, for example, "use moose to search for <term>".

### opencode

In `opencode.json`:

```json
{
  "mcp": {
    "moose": {
      "type": "remote",
      "url": "https://moose.<tailnet>.ts.net/mcp",
      "headers": { "Authorization": "Bearer {env:MOOSE_PAT}" }
    }
  }
}
```

### Pi

Pi has no native MCP support, so it uses the `moose` CLI through its shell tool. Install the CLI (`make build` puts it in `dist/moose`), log in once, and Pi can call it:

```sh
moose login --url https://moose.<tailnet>.ts.net   # reads the PAT from stdin
moose search "quarterly plan" --json
moose get <id>   # prints content to stdout
```

### Smoke test

```sh
MOOSE_URL=https://moose.<tailnet>.ts.net MOOSE_PAT=<admin PAT> \
MOOSE_E2E_QUERY=<term> MOOSE_E2E_DOC_ID=<shared file id> make e2e
```

It checks health, auth (including the 401 challenge), sources, search, get, the not-found exit code, MCP `initialize` and `tools/list`, and the audit log.

## Releases and versions

Each server is versioned independently with a prefixed git tag: `drive/vX.Y.Z` for `moose-drive` and `moose-drive-lambda`, `email/vX.Y.Z` for `moose-email`, `calendar/vX.Y.Z` for `moose-calendar`. The Makefile derives `VERSION_DRIVE`, `VERSION_EMAIL` and `VERSION_CALENDAR` from `git describe --match 'drive/v*'`, `--match 'email/v*'` and `--match 'calendar/v*'` and strips the prefix, so the tag `drive/v0.2.0` builds as version `0.2.0` (`dist/moose-drive --version`). Untagged commits report the short sha, plus `-dirty` for a modified tree.

```sh
git tag drive/v0.2.0 && git push origin drive/v0.2.0
git tag email/v0.1.0 && git push origin email/v0.1.0
git tag calendar/v0.1.0 && git push origin calendar/v0.1.0   # only after docs/acceptance/calendar.md shows every step passed
```

CI checks out full history and tags so these versions resolve. Override a version with `make build VERSION_DRIVE=1.2.3`.

## moose-approver

`moose-approver` is the passkey approval service that `moose-email` asks before anything irreversible: sending mail, enabling send on an account, trusting contacts, signing in to the dashboard. It rides the `email/v*` version line and has its own table, its own KMS keys and its own rpId.

- `moose-approver enroll` prints a link that enrolls the first passkey. The token is stored only as a sha256, works once and expires in 15 minutes.
- `moose-approver pubkey` prints the receipt public key to pin in moose-email. `moose-approver sweep` expires overdue requests and deletes their previews; on Lambda an EventBridge schedule runs it.
- Config: the `approver:` section (`rp_id`, `origin`, `owner`, `signing_key_id`, `kms_key_id`) plus `MOOSE_APPROVER_HMAC_SECRET_ARN` and, in prod, `MOOSE_APPROVER_REVOCATION_TABLE` (moose-email's table, read directly for workspace-session revocation rows). For local runs set `MOOSE_APPROVER_DEV_KEY` (base64, 32 bytes) and `MOOSE_APPROVER_HMAC_SECRET` (32+ characters); without a signing key the dev server makes an ephemeral one and logs its public key.
- `make lambda-approver` builds the Lambda zip. `make a11y-approver` runs axe-core over every page in a browserless Chromium container.

## License

Moose is open source software released under the [MIT License](LICENSE).
