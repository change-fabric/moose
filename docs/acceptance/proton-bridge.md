# Proton Mail Bridge acceptance run

Status: FAILED on 2026-12-14 (Bridge 3.27.2, MacBook, loopback). Step 1 passed; steps 2 to 8 failed on one cause, recorded below. The harness is `internal/email/smtpimap/protonbridge_test.go`
(build tag `protonbridge`, not in CI). Nothing here gates prod: `email.proton.enabled`
ships off and flips only in its own PR after this page says `passed`.

Run on a machine that has Proton Mail Bridge on loopback, with no AWS and no prod:

    MOOSE_PROTON_ENV_FILE=<file with the ten PROTON_BRIDGE_* values> \
      scripts/proton-env-run make proton-bridge-test

The log carries counts, booleans and mailbox names only: no credential, address,
subject, body or fingerprint. Record the result of each step below without values.

| Step | Expected | Result |
| --- | --- | --- |
| 1. Pin capture (`Probe`, `1_pin_capture`) | a 64 hex SHA-256 of the leaf, with no login | PASS: 64 hex pin captured over IMAP STARTTLS, no login |
| 2. STARTTLS on IMAP and SMTP with the pin (`2_tls_both_protocols`) | `Verify` passes; a wrong pin fails with `certificate_changed` | PARTIAL: SMTP STARTTLS + AUTH and IMAP STARTTLS + LOGIN with the pin succeeded; `Verify` then failed on the mailbox LIST (see Finding 1) |
| 3. List mailboxes (`3_list`) | INBOX, Drafts, Sent, Trash present | FAIL: Finding 1 |
| 4. Search (`4_search`) | INBOX page returns; a subject search returns that message | FAIL: Finding 1 (no mailbox list) |
| 5. Fetch a message (`5_fetch`) | body and Message-ID present; reading does not set `\Seen` | NOT RUN: step 4 returned no message (Finding 1) |
| 6. Fetch an attachment (`6_attachment`) | bytes read are non-zero (skipped if the account has none) | FAIL: Finding 1 |
| 7. Draft create, update, keyword (`7_draft_round_trip`) | `$moose-d-<token>` on exactly one message after update and re-select; `PERMANENTFLAGS` has `\*` | FAIL: Finding 1 at `CreateDraft`; keyword survival and `PERMANENTFLAGS` not observed |
| 8. Dry-run send (`8_dry_run_send`) | status `would_send`, `DryRun` true, zero `SendDraft` calls | FAIL: Finding 1; no send reached SMTP |
| 9. Sent copy and Message-ID of a message Bridge itself sent | observed, else `unknown` | unknown: no Bridge-sent message was available |

## Findings

1. Bridge (Gluon) rejects `LIST "" "*" RETURN (SPECIAL-USE)` with an untagged ` BAD [Error offset=14]: expected CR`,
   which go-imap cannot parse, so `session.load` fails and every call that lists mailboxes fails. Bridge advertises no
   LIST-EXTENDED or SPECIAL-USE capability but already returns the `\Sent`, `\Drafts`, `\Trash`, `\Junk`,
   `\Archive`, `\All` attributes on a plain `LIST "" "*"`. Observed with a raw client against the same Bridge. Fix
   (own PR, Phase 6): request RETURN only when the server advertises SPECIAL-USE; then rerun this page.
2. Settled by the run: IMAP STARTTLS on 1143 with a self-signed leaf, pinned by SHA-256, works; `LOGIN` is accepted
   (capabilities then include `MOVE`, `UIDPLUS`, `UNSELECT`, `IDLE`; no `SPECIAL-USE`, no `LIST-EXTENDED`).
3. The Bridge values spell the security as upper case (`STARTTLS`); the harness lowercases them, and the Phase 2
   connect path should too.
4. From a Go container the host's Bridge is reached as `host.docker.internal` (the Makefile's `PROTON_DIAL_HOST`); TLS
   still names the configured host and the pin is what is trusted.

## UNVERIFIED Bridge assumptions

Each stays unverified until a row above or a recorded observation settles it.
Unknown means conservative.

- IMAP security mode "SSL" on Bridge v3 versus STARTTLS: STARTTLS on 1143 and SMTP STARTTLS on 1025 verified (steps 1, 2); SSL mode not tried.
- SMTP submission files its own Sent copy, so moose must not append a second.
- The Message-ID is preserved, or rewritten, on submission.
- Custom IMAP keywords survive (step 7).
- `PERMANENTFLAGS` includes `\*` (step 7).
- Drafts behave: APPEND, flag, replace, delete (step 7).
- Labels appear as `Labels/` folders.
- Moving into a label removes the message from INBOX.
- Gluon search limits (which criteria it honours).
- The Sent copy takes about 30 seconds to be indexed.
- A paid Proton plan is required for Bridge.

## Step 9: real send over Bridge SMTP (added after the first run)

Not run yet. It submits one message through `SendDraft`, the function the approved-send path uses, when `PROTON_BRIDGE_REAL_SEND_TO` is set (recipient from the environment, never committed; the user is present). It records the Message-ID Bridge keeps and whether Sent ends up with a duplicate after about 40 s. It does NOT prove the approved-send flow: Bridge keeps no custom IMAP keywords on Drafts, so that flow needs the no-draft proton send route (the lead's Phase 2).
