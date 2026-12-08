# Principles

Each rule names how it is held. `Enforcer:` names a Go test that CI runs and
that fails when the rule breaks. `Advisory:` names the file a reviewer checks,
because no test covers it yet. `make docs-check` fails if a rule has neither
or a named test or path is gone.

## Irreversible actions need a passkey

Sending mail, enabling send on an account, trusting contacts and changing
events with attendees each need the owner's passkey approval. A send sends
only the message stored at approval time.

Enforcer: internal/email/sendflow/sendflow_test.go TestSendsExactlyTheApprovedSnapshotNotTheEditedDraft
Enforcer: internal/email/sendflow/sendflow_test.go TestSendRefusedWhileSendEnabledIsFalse
Advisory: internal/approver/webauthn

## Live switches ship off

`email.microsoft.enabled` and `email.calendar.invite.live` stay false in
committed config until the matching run in `docs/acceptance/` passes.
`email.send.live` is the one exception: it is on in prod, where every send
still needs a passkey approval and fits the hourly cap.

Enforcer: internal/config/config_test.go TestShippedLambdaCalendarFlags
Advisory: deploy/lambda/moose-email.yaml

## Containers, not host installs

Go runs in Docker through `scripts/go`, Node through `scripts/node`, the hub
runs under Docker Compose, and browser checks run in a browserless Chromium
container. Nothing is installed on the host as a toolchain or daemon.

Advisory: scripts/go
Advisory: scripts/node

## No runtime Node

The web app under `web/` is built at build time in the pinned node image,
committed under `internal/webui/app` and embedded in the Go binaries with
`go:embed`. No server, Lambda or container runs Node, and serving the bundle
needs nothing but the embedded bytes. CI rebuilds the bundle and fails on any
difference from the committed files.

Enforcer: internal/webui/assets_test.go TestEmbeddedAssetsServedWithoutNode

## No stored mail content

Bodies and search results pass through on request. Attachments sit in a
private bucket for about an hour until the sweeper deletes them; extracted
text is never stored. Credentials are KMS-sealed.

Enforcer: cmd/moose-attach-sweeper/main_test.go TestRunDeletesOldObjectsAndPublishesTheMetric
Enforcer: internal/accounts/envelope/envelope_test.go TestRoundTripAndNoPlaintextInBlob

## Every route is named in ingress.tf

The HTTP API lists each route explicitly. There is no catch-all, so a path
not named there is a 404 from API Gateway and never reaches a function.

Advisory: deploy/terraform/email/ingress.tf
