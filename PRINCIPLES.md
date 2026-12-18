# Principles

Each rule names how it is held. `Enforcer:` names a Go test that CI runs and
that fails when the rule breaks. `Advisory:` names the file a reviewer checks,
because no test covers it yet. `make docs-check` fails if a rule has neither
or a named test or path is gone.

## Irreversible actions need a passkey

Sending mail, enabling send on an account, trusting contacts and changing
events with attendees each need the owner's passkey approval. A send sends
only the message stored at approval time. An account's logo never stands
beside an address that looks like another account's, nor beside an account
that shares its display name and, when the request is made, wears the same
stored picture. Same means byte for byte after moose redraws it: the same
file uploaded twice is caught, a re-encoded or resized copy is not.

Enforcer: internal/approver/view/view_test.go TestViewNamesTheLogoUnlessItCouldVouchForALookAlike
Enforcer: internal/email/sendflow/sendflow_test.go TestSendsExactlyTheApprovedSnapshotNotTheEditedDraft
Enforcer: internal/email/sendflow/sendflow_test.go TestSendRefusedWhileSendEnabledIsFalse
Enforcer: internal/email/sendflow/execute_test.go TestTwoWorkersRaceExactlyOneSends
Enforcer: internal/email/sendflow/execute_test.go TestLeaseDiesAfterDispatchStartedGoesUnknownNeverResent
Enforcer: internal/approvalsweep/send_exec_test.go TestInvokeLostSweeperSendsExactlyOnce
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

Bodies and search results pass through on request. The one retained copy of
an approval is KMS-sealed: its content (body, recipients, calendar fields) for
`approver.history.content_days` (default 90, at most 365) and its decision
metadata (kind, account, state, times, outcome; no content, no recipient
addresses) for `approver.history.metadata_days` (default 365, at most 730), and
then TTL deletes both. The live preview keeps its 24 hour cap. The request row
holds hashes and metadata only, and no writer puts content in it. The approver
table has no point-in-time recovery, so deletion is real within the DynamoDB
TTL lag (up to 48 hours), and readers check expiry. Attachments sit in a
private bucket for about an hour until the sweeper deletes them; extracted
text is never stored. Credentials are KMS-sealed.

The one picture moose stores is an account logo the owner uploads: redrawn as
a 128 pixel PNG (at most about 50 KB, nothing of the original file), in a row
of its own in the email table until it is replaced, removed or the account is
disconnected. That table has point-in-time recovery, so a deleted logo stays
restorable from its backups for up to 35 days. An approval's sealed preview
holds the logo's random id. The picture is served without a sign-in to
whoever has that id, because an approval link opens without one; a new upload
gets a new id and a removed logo's id stops working. The preview also holds
the SHA-256 of each account's picture, to tell accounts that wear the same
one.

Enforcer: cmd/moose-attach-sweeper/main_test.go TestRunDeletesOldObjectsAndPublishesTheMetric
Enforcer: internal/accounts/envelope/envelope_test.go TestRoundTripAndNoPlaintextInBlob
Enforcer: internal/approver/store/store_test.go TestHistoryContentSealedNoPlaintext
Enforcer: internal/approver/store/store_test.go TestHistoryTTLFollowsConfig
Enforcer: internal/approver/store/store_test.go TestRequestRowHoldsNoContent
Enforcer: internal/approver/store/store_test.go TestMigrateRequestContentLeavesNoPlaintext
Enforcer: internal/approver/store/store_test.go TestMigrateRequestContentIdempotent
Enforcer: internal/approver/store/store_test.go TestMigrateRescanAfterDrainFailsOnLegacyContent
Enforcer: internal/approver/store/store_test.go TestReaderAcceptsLegacyAndSealedRows
Enforcer: internal/approver/history_test.go TestWritersEmitSealedShapeOnly
Enforcer: internal/email/outbox/outbox_test.go TestOutboxHoldsNoPayload
Enforcer: internal/config/config_approver_test.go TestHistoryRetentionBounds
Enforcer: internal/accounts/logo/logo_test.go TestNormalizeDropsMetadataAndTrailingBytes
Enforcer: internal/accounts/logo/logo_test.go TestNormalizeBoundsTheStoredSize
Enforcer: internal/accounts/connect/logo_test.go TestLogoIsDeletedOnDisconnect
Enforcer: internal/accounts/connect/logo_test.go TestLogoIsServedByIDWithoutASession

## Every route is named in ingress.tf

The HTTP API lists each route explicitly. There is no catch-all, so a path
not named there is a 404 from API Gateway and never reaches a function.

Advisory: deploy/terraform/email/ingress.tf
