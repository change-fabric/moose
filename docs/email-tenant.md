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
(moose writes records, never the zone), the account's GitHub OIDC provider,
Docker, Terraform 1.10 or later, and a phone with a passkey authenticator.

## 1. Google OAuth client

1. In a Google Cloud project enable the Gmail API (and the Google Calendar API
   for calendar).
2. OAuth consent screen: External, published "In production", unverified. The
   owner clicks through the unverified-app warning once per account.
3. Scopes: `gmail.readonly`, `gmail.compose`, and for calendar
   `calendar.events` and `calendar.readonly` (requested only at Grant calendar).
4. Create a Web application client with redirect URI
   `https://<domain_name>/connect/google/callback` (`terraform output
   google_redirect_uri` prints it).

## 2. Microsoft Entra app (optional)

Microsoft stays off (`email.microsoft.enabled: false` in
`deploy/lambda/moose-email.yaml`) until `docs/acceptance/microsoft-mail.md`
passes. Registering the app does not turn it on.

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
and OAuth issuer, fixed once passkeys exist), `route53_zone_id`, `owner`,
`github_repository_id` (`gh api repos/<owner>/<repo> --jq .id`),
`budget_emails`, `budget_limit_usd`, optional `alarm_emails`, `env`, `region`
and `aws_profile`.

## 4. Build, plan, apply

```
make lambda-email lambda-calendar lambda-approver lambda-sweeper tf-validate
terraform -chdir=deploy/terraform/email init
terraform -chdir=deploy/terraform/email plan -var-file=env/prod.tfvars -out=tf.plan
terraform -chdir=deploy/terraform/email apply tf.plan
```

The first apply waits a few minutes on ACM DNS validation.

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
2. `make build approver-enroll` prints a single-use link (15 minutes). Open it
   on the phone and register the passkey. Passkeys are the only approval method.
3. Open `terraform output -raw connect_url`, sign in with the passkey, and
   connect each Google account. Press Grant calendar per account for calendar.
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
accepted it and the Sent copy is not seen yet. `sent_mismatch` logs
`ALARM sent_mismatch` and turns the Microsoft kill switch on for the owner.

Attachments live about an hour and the sweeper runs every 15 minutes.
Teardown: set `deletion_protection = false` and apply before destroying.
