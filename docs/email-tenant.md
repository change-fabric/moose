# Deploying a moose-email tenant

moose-email is single-tenant: one AWS account, one owner, one domain, one
Google OAuth client. `deploy/terraform/email` builds one HTTP API on the
domain in front of `moose-email` (MCP at `/email/mcp`, the OAuth server, the
connect page), `moose-calendar` (`/calendar/mcp`) and `moose-approver`
(`/approve`), plus DynamoDB tables, KMS keys, Secrets Manager entries, an
attachments bucket with its sweeper, alarms, a budget and a GitHub deploy role.
A second tenant repeats every step in its own AWS account with its own domain,
OAuth clients, state key and passkey; nothing is shared.

Prerequisites: an existing state bucket, a Route53 hosted zone for the domain
(moose writes records, never the zone) or access to the domain's DNS host
("External DNS" below), the account's GitHub OIDC provider,
Docker, Terraform 1.11 or later, and a phone with a passkey authenticator.

## 1. Google OAuth client

1. In a Google Cloud project enable the Gmail API (and the Google Calendar API
   for calendar).
2. OAuth consent screen: External, published "In production", unverified. The
   owner clicks through the unverified-app warning once per account.
   On the Branding page:
   - App domain, for an unmodified deployment, uses the shared Change Fabric
     pages: home page `https://www.changefabric.org/moose`, privacy policy
     `https://www.changefabric.org/privacy`, terms
     `https://www.changefabric.org/terms`.
   - Authorized domains: `changefabric.org`, your own registrable domain
     (`example.com` for `moose.example.com`), and the domain of any page you
     link instead of the shared ones.
   - Support and developer contact emails are yours, not Change Fabric's.

   The shared policy covers an unmodified moose and names you, the operator, as
   responsible for the data. You must still tell your users who you are, how to
   reach you, where moose is hosted and anything you changed, added or set
   differently. If you change what moose collects or keeps, link to your own
   policy instead, on the same domain as your home page, as Google advises.
   Applying for Google verification also requires a home page on a verified
   domain you own.
3. Scopes: `gmail.readonly`, `gmail.compose`, and for calendar
   `calendar.events` and `calendar.readonly`. With calendar on, Connect asks for
   all four at once. Disconnecting a Google account also revokes its grant at
   Google, which covers the whole Google Cloud project: any other app in that
   project loses access to that Google account too. Give moose its own project.
4. Create a Web application client with redirect URI
   `https://<domain_name>/connect/google/callback` (`terraform output
   google_redirect_uri` prints it).

## 2. Microsoft Entra app (optional)

Microsoft is off by default, and the committed yaml keeps it off until
`docs/acceptance/microsoft-mail.md` passes. Registering the app does not turn it
on. To turn it on for your tenant, set `microsoft_enabled = true` in your tfvars,
then plan and apply; do not edit the yaml. Set `microsoft_client_id` and store
the client secret first (section 5), or both MCP servers fail at startup.

The variable sets `MOOSE_EMAIL_MICROSOFT_ENABLED` on moose-email and
moose-calendar, which overrides `email.microsoft.enabled` in both directions: if
you turned Microsoft on by editing the yaml, set the variable too or the next
apply turns it off. True also schedules moose-email's staged-send sweep every 15
minutes and adds the `staged-sends-account-unavailable`, `staged-sends-errors`
and `staged-sweep-silent` alarms.

1. App registrations, New registration, account types "any organizational
   directory and personal Microsoft accounts".
2. Redirect URI, platform Web: `https://<domain_name>/connect/microsoft/callback`.
3. Manifest: `api.requestedAccessTokenVersion` = `2`, or personal accounts get
   v1 tokens moose cannot read.
4. Delegated Graph permissions: `Mail.ReadWrite`, `Mail.Send`,
   `offline_access`, `openid`, `profile`, `email`, `User.Read`; for calendar
   add `Calendars.ReadWrite` and `Calendars.Read.Shared`.
5. New client secret (24 months at most). Copy the value and its expiry.
6. In `prod.tfvars` set `microsoft_client_id` and
   `microsoft_client_secret_expires_on` (YYYY-MM-DD). The date schedules a
   reminder on the alerts topic 30 days before expiry.

The app is unverified. Many work tenants block user consent to unverified
apps; the connect page then offers an admin consent link. Personal accounts
consent on their own.

### Rotate the Microsoft client secret

The reminder fires 30 days before expiry. An expired secret moves every
Microsoft account to `needs_reauth`. Rotation needs no reconnects, because
refresh tokens belong to the app, not the secret.

1. In Entra add a new client secret on the same app. Keep the old one.
2. Store it with the command from
   `terraform -chdir=deploy/terraform/email output -raw microsoft_oauth_secret_put`
   (JSON `{"client_secret": "<value>"}`). Force a cold start: deploy a new zip
   or change the function description.
3. Check `email_list_accounts` shows the Microsoft accounts `ok` and an
   `email_search` returns results.
4. Delete the old secret in Entra.
5. Set the new `microsoft_client_secret_expires_on`, then plan and apply.

If accounts show `needs_reauth`, put the old value back while it exists.

## 3. Terraform inputs

Copy `backend.tf.example` to `backend.tf` and `env/prod.tfvars.example` to
`env/prod.tfvars` (both gitignored). Set `domain_name` (also the passkey rp id
and OAuth issuer, fixed once passkeys exist), `route53_zone_id` (unless
`external_dns`, see below), `owner`,
`github_repository_id` (`gh api repos/<owner>/<repo> --jq .id`),
`budget_emails`, `budget_limit_usd`, optional `alarm_emails`, `env`, `region`
and `aws_profile`.

### Hostnames

`domain_name` has no default and nothing else in the repo names a domain, so
every deployer picks their own. Any hostname in a Route53 zone you control
works, and so does a subdomain whose DNS is elsewhere ("External DNS" below).
The convention the examples follow is `moose.<your domain>` for production and
`moose.staging.<your domain>` for a staging or QA stack, each under its own
`env` and state key (for example `moose/email-qa`), so two stacks can share an
account and a zone. A business on `acme.com` might use `moose.acme.com` and
`moose.staging.acme.com`, or `agents.acme.com` and
`agents.staging.acme.com`; nothing needs the word moose.

The QA mail host's name defaults to `qa-mail.<domain_name>`. Set
`qa_mail_hostname` to use another name in the same zone. `domain_name` is the
passkey rp id, so changing it later orphans enrolled passkeys.

### External DNS

When the domain's DNS is not in Route53, set `external_dns = true` and leave
`route53_zone_id` out. Terraform then writes no DNS record, and you add two
CNAMEs at the DNS host. `domain_name` must be a subdomain such as
`moose.example.com`, because a CNAME cannot sit on the bare domain. If the
domain has CAA records, one must allow `amazon.com`. The QA mail host needs
Route53, so `qa_mail_enabled` must stay false.

The full apply waits for the certificate, so create the certificate first:

1. After the build and `init` in section 4, create only the certificate:

   ```
   terraform -chdir=deploy/terraform/email plan -var-file=env/prod.tfvars -target=aws_acm_certificate.this -out=tf.plan
   terraform -chdir=deploy/terraform/email apply tf.plan
   terraform -chdir=deploy/terraform/email output external_dns_validation_records
   ```

2. Add that CNAME at the DNS host. Many hosts append the domain to the name
   field themselves: for `moose.example.com` enter `_<token>.moose`, not the
   full name. Keep the record for good, because ACM renews the certificate
   through it.
3. Run the full plan and apply from section 4. It waits until ACM sees the
   record and fails after 75 minutes if it does not; fix the record and apply
   again.
4. Run `terraform -chdir=deploy/terraform/email output external_dns_host_record`
   and add that CNAME too. The site answers once it resolves.

## 4. Build, plan, apply

```
make lambda-email lambda-calendar lambda-approver lambda-sweeper tf-validate
terraform -chdir=deploy/terraform/email init
terraform -chdir=deploy/terraform/email plan -var-file=env/prod.tfvars -out=tf.plan
terraform -chdir=deploy/terraform/email apply tf.plan
```

The first apply waits a few minutes on ACM DNS validation. With `external_dns`,
follow "External DNS" in section 3 first.

Routes for the workspace UI: `GET /assets/{proxy+}` goes to moose-approver and
serves the hashed, embedded web bundle (immutable cache). The JSON APIs need
no new route: `/connect/api/*` rides `ANY /connect/{proxy+}` (moose-email) and
`/approve/queue/api/*` plus the history shell ride `ANY /approve/queue/{proxy+}`
(moose-approver). Until the web bundle ships, `/assets/*` answers 404 from the
approver. Apply this route before the code that uses it.

## 5. Secrets, passkey, connectors

1. Store the Google client with the command from
   `terraform output -raw google_oauth_secret_put`. Terraform holds only the
   empty secret, so the value stays out of state. With Microsoft on, store
   its client secret the same way from `microsoft_oauth_secret_put`, or both
   MCP servers fail at startup.
2. `AWS_PROFILE=<your profile> make build approver-enroll` prints a single-use link (15 minutes). Open it
   on the phone and register the passkey. Passkeys are the only approval method.
3. Open `terraform output -raw connect_url`, sign in with the passkey, and
   connect each Google account. moose connects the mail and calendar you allow;
   an account with no Gmail connects for its calendar alone. An account
   connected for mail only gets calendar later with Grant calendar.
4. Add custom connectors for `terraform output -raw mcp_url` and
   `calendar_mcp_url`. Each signs in separately.
5. `email_list_accounts` should list every account with `send_enabled: false`.

Calendar reads and solo events are on for Google (`email.calendar.enabled`).
Invites to other people stay off (`email.calendar.invite.live`) until
`docs/acceptance/calendar.md` passes.

## 6. Turning on sending

1. Run `email_account_enable_send` for the account, check the FROM banner on
   the approval page, and approve with the passkey.
2. Dry run: draft to yourself, `email_request_send`, approve, then
   `email_send_status` reports `would_send`.
3. Open a PR setting `send.live: true` in `deploy/lambda/moose-email.yaml`,
   merge, rebuild `make lambda-email`, and deploy the zip.
4. Send one message to yourself and confirm it in Sent.

## Inspecting approval history (read only)

When a history row looks wrong, read it; never write or delete prod rows.

- API: `GET /api/history` (signed in as the owner).
- DynamoDB: `./scripts/aws dynamodb query` on the approvals table with
  `PK = HIST#<owner>` and `begins_with(SK, 'M#')` for the message rows, plus
  the `C#` row for the content record.

A row without content shows a title from its kind and the account id; that is
rendering, not missing data.

## Proton Mail through Bridge

moose-email runs as a Lambda with no VPC, and Proton Bridge listens only on a
machine you own, so the Lambda reaches it over your tailnet. The Lambda joins
as an ephemeral node tagged `tag:moose-lambda` and dials a gateway on the
Bridge host (tagged `tag:proton-bridge`) at IMAP port 1143 and SMTP submission
port 1025. Only provider `proton` uses this path; Google, Microsoft and
SMTP/IMAP accounts dial as before.

1. Tailnet policy. Add both tags to `tagOwners`, and one grant letting
   `tag:moose-lambda` reach `tcp:1143` and `tcp:1025` on `tag:proton-bridge`
   and nothing else. You paste it in the admin console; moose never edits it.
2. OAuth client. Create a Tailscale OAuth client allowed to mint auth keys for
   `tag:moose-lambda`. Put its id and secret in two SSM Parameter Store
   SecureString parameters (default names
   `/moose/tailscale/TAILSCALE_LAMBDA_OAUTH_CLIENT_ID` and
   `/moose/tailscale/TAILSCALE_LAMBDA_OAUTH_CLIENT_SECRET`) with
   `aws ssm put-parameter --type SecureString --name <name> --value <value>`,
   so the values stay out of Terraform state and the function environment.
3. Gateway. Run the Bridge gateway on the Bridge host as a tailnet node tagged
   `tag:proton-bridge`, listening on 1143 and 1025.
4. Terraform. In `env/prod.tfvars` set `proton_bridge_enabled = true` and
   `proton_bridge_imap_host` / `proton_bridge_smtp_host` to the gateway's
   tailnet name (see `env/prod.tfvars.example`; ports and `starttls` default
   to 1143, 1025 and `starttls`). If a customer managed KMS key encrypts the
   parameters, also set `proton_bridge_ssm_kms_key_arn`. The plan then adds
   `ssm:GetParameter` on those two parameters only and the
   `MOOSE_EMAIL_PROTON_*` variables to moose-email. With the flag false
   (the default) the only variable is `MOOSE_EMAIL_PROTON_ENABLED=false`, which
   keeps Proton off: moose-email does not start with Proton on and no gateway.
   Prod keeps Proton on, so its tfvars must set `proton_bridge_enabled = true`;
   leaving it unset turns Proton off at the next apply.
5. Switch. With the gateway on, `email.proton.enabled` in
   `deploy/lambda/moose-email.yaml` decides, and it is true. To turn Proton off,
   set it false and redeploy: existing requests stay, but approved Proton sends
   are blocked.

Errors you may see: `tailnet_unavailable` (the Lambda could not join the
tailnet or did not find the gateway in the peer list; check the OAuth
parameters and the tags) and `proton_gateway_unreachable` (the gateway was
found but did not answer; the Bridge host is off or asleep). Neither retries
forever: join is capped at 10 seconds, peer lookup and dial at 5 seconds each,
and the whole connection attempt at 30 seconds. The dialer refuses any address
other than the two configured gateway endpoints. A warm Lambda reuses one
tailnet node, so only the first Proton request after a cold start pays the
join (about a second in a measured run).

## Operating it

Kill switch: `moose-email kill-switch on [reason]`, `off`, `status`. Every
send checks it, so it applies at once. `provider=microsoft` scopes it.

Per account: an hourly send cap, and send can be disabled from the connect
page or `email_account_enable_send` with `enable: false` (no approval).

Alarms: function errors, throttles and duration, API 5xx and 4xx bursts,
DynamoDB errors and throttles, the sweeper, and the Microsoft secret reminder
all notify `moose-<env>-alerts`.

Send guarantees: Gmail sends the stored approved bytes exactly. Microsoft
sends a staging draft built from the approved snapshot, then finds the Sent
copy by immutable id and checks from, recipients, subject and text body.

Send states: `unknown` is never retried; check Sent (Microsoft keeps looking
for 24 hours, then reports `needs_operator`). `submitted` means Exchange
accepted it and the Sent copy is not seen yet. moose looks for that copy by
staging id straight away and again 3, 9 and 21 seconds after the send (the
approval event itself makes the looks that fall due in its first 15 seconds,
usually those at 0, 3 and 9, fewer when the provider is slow), then every 2
minutes, 8 looks in all over about 8 minutes; after that the staged-send sweep
looks every 15 minutes. `sent_mismatch` logs `ALARM sent_mismatch` and turns
the Microsoft kill switch on for the owner.

Approval history. The approver keeps the full content of each approval
(body, recipients, calendar fields) KMS-sealed for `approver.history.content_days`
(default 90, 1 to 365) and its decision metadata (no content, no recipient
addresses) for `approver.history.metadata_days` (default 365, from
`content_days` to 730), set in `moose.yaml` and checked at startup. TTL deletes
both. The approver table keeps point-in-time recovery off on purpose: a
point-in-time copy would hold sealed content past its retention, so deletion is
real within the DynamoDB TTL lag (up to 48 hours) and readers check expiry.
Do not turn it on without amending PRINCIPLES.md.

Request rows hold hashes and metadata only from Deploy 1 on; the content moves
to the sealed history row. Existing rows written before Deploy 1 still hold it
in the clear until `moose-migrate-request-content` seals them. Run it after the
approver is deployed, with the approver's environment (`MOOSE_CONFIG`,
`MOOSE_DYNAMO_TABLE`, the KMS key id) and a role that can scan the table:

```
moose-migrate-request-content --dry-run   # counts the legacy rows, writes nothing
moose-migrate-request-content             # seals them, waits 30 minutes, re-scans
```

It is idempotent. The 30 minute drain window is longer than the 15 minute
receipt life and the 5 minute challenge life, so no Lambda instance from before
the deploy can still be writing; the re-scan then fails the run (non-zero exit)
if any unsealed content remains, and running it again clears that.

Rollback. After Deploy 1, rolling the approver back to a pre-redesign binary is
unsupported for requests created after Deploy 1: that binary reads
`Request.Payload`, which new rows no longer carry. Roll forward, or roll back to
the Deploy 1 build itself. A pre-redesign binary ignores the new row prefixes
(`HIST#`, `OWNQ#`, `VER#`), so rows from before Deploy 1 stay readable by it.

Outcomes. moose-email tells the approver what happened to an approved request
(`POST /approve/api/requests/{id}/outcome`, signed with the service secret), so
history can say `sent`, not just `approved`. The ledger transition and an
`OUTBOX#<request id>#<seq>` row in the email table are one transaction; the push
runs inline after the status call and deletes the row, and the sweeper retries
the rest with exponential backoff (30 seconds doubling to 6 hours) for up to 7
days, then logs `ALARM outcome_push_stuck`. Rows never hold message content. A
late or conflicting report resolves by precedence sent, uncertain, failed,
expired; `uncertain` moves to `failed` only through an operator reconcile
(`ResolveUnknown`). The sweeper Lambda reads the email table and the service
secret for this; `moose-email sweep-sends` runs the same step by hand.

Approvals no agent came back for. An approved invite enable or contact trust
batch is applied by the sweeper if the agent never calls again: each one is
marked (`APPRSWEEP#<request id>`) when it is created, and the sweeper applies it
through the same code as the agent's call, then drops the marker. A receipt that
can no longer verify (it lapsed after 15 minutes) closes the request as expired,
counts `ApprovalsSweepFailed` and fires the `approvals-sweep-failed` alarm; History
shows the request as expired, not approved.

Send on approval. An approved send, send batch or send enable runs without the
agent. The approver commits the approval first, then invokes moose-email
asynchronously with an event that carries only the request id
(`internal/approvalevent`; the approver role holds `lambda:InvokeFunction` on
moose-email and nothing else). One order-independent executor,
`sendflow.Service.Execute`, handles the event, the sweeper and
`email_send_status` alike, keyed by request id:

- A send applies the account's approved enable first; with the enable still
  unapproved it stays pending and the page reads `waiting_for_enable`. An enable
  applies, then runs every approved send of the account that waited for it.
- The ledger row is claimed with a lease (`lease_owner`, `lease_expires` two
  minutes out). A live lease is never taken over. The row moves to `dispatching`
  just before the provider call and that write sets `dispatch_started`.
- A worker that dies before `dispatch_started` leaves a stale lease, and the next
  executor retries the send once. A worker that dies after it leaves a row that
  becomes `unknown`: it is never resent, and the existing Sent-folder check
  resolves it (`ResolveUnknown`, above).
- A claimed send stopped by a block never goes out late. Sending switched off
  for the account ends it unsent at once. The kill switch or a reconnect holds
  it for at most 15 minutes from the claim (the receipt lifetime), after which
  it ends unsent too. Account, kill switch and send flag are read again right
  before the provider call.
- Each enable request is judged on its own: an older enable whose receipt
  lapsed reports `receipt_invalid` for itself and does not stop a newer one.
  Disable cancels an enable even mid-apply: the request is marked consumed by
  a conditional write before sending is turned on.
- Execution states on the approval page: `sending`, `sent`, `failed`,
  `retrying`, `waiting_for_enable`, `uncertain`, `would_send`.

The sweeper is the backstop: it runs every minute, finds approved sends and
enables by their marker, and invokes moose-email with the same event
(`lambda:InvokeFunction` on moose-email is its one added grant). An event that
still fails after Lambda's retries goes to the `approval-events-dlq` queue and
fires `approval-events-dead-letters`; the sweeper still sends the approval, so
that alarm means "find out why the events fail", not "a send was lost".

The sweeper runs every minute and an approval's receipt lives 15 minutes, so an
approved send whose event was lost goes out well inside the receipt lifetime.
Teardown: set `deletion_protection = false` and apply before destroying.
