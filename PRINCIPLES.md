# Principles

Each rule names its enforcer: a file that fails, tests or refuses when the
rule breaks, or `advisory` when it rests on review. Add a principle only with
an enforcer.

## Irreversible actions need a passkey

Sending mail, enabling send on an account, trusting contacts and changing
events with attendees each need the owner's passkey approval. A send sends
only the message stored at approval time.

Enforcer: internal/email/sendflow/sendflow_test.go, internal/approver/webauthn

## Live switches ship off

`email.microsoft.enabled` and `email.calendar.invite.live` stay false in
committed config until the matching run in `docs/acceptance/` passes.
`email.send.live` is the one exception: it is on in prod, where every send
still needs a passkey approval and fits the hourly cap.

Enforcer: internal/config/config_test.go, cmd/moose-email/send_test.go

## Containers, not host installs

Go runs in Docker through `scripts/go`, the hub runs under Docker Compose, and
browser checks run in a browserless Chromium container. Nothing is installed
on the host as a toolchain or daemon.

Enforcer: scripts/go

## No stored mail content

Bodies and search results pass through on request. Attachments sit in a
private bucket for about an hour until the sweeper deletes them; extracted
text is never stored. Credentials are KMS-sealed.

Enforcer: cmd/moose-attach-sweeper, internal/accounts/envelope

## Every route is named in ingress.tf

The HTTP API lists each route explicitly. There is no catch-all, so a path
not named there is a 404 from API Gateway and never reaches a function.

Enforcer: deploy/terraform/email/ingress.tf
