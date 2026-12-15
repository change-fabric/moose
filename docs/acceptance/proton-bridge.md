# Proton Mail Bridge acceptance run

Status: PARTIAL on 2026-12-14 (Bridge 3.27.2; MacBook and Mac Mini, loopback). Steps 1 to 6 pass and one real send was received; drafts (steps 7 and 8) are unsupported on Bridge. The harness is `internal/email/smtpimap/protonbridge_test.go`
(build tag `protonbridge`, not in CI). Nothing here gates prod: `email.proton.enabled`
was turned on in prod by the owner's go-live decision of 2026-12-15, ahead of a full `passed`.

Run on a machine that has Proton Mail Bridge on loopback, with no AWS and no prod:

    MOOSE_PROTON_ENV_FILE=<file with the ten PROTON_BRIDGE_* values, plus an optional PROTON_BRIDGE_CERT_SHA256> \
      scripts/proton-env-run make proton-bridge-test

`PROTON_BRIDGE_PROFILE=<name>` reads `PROTON_<NAME>_BRIDGE_*` instead, so one file can hold two hosts.
`PROTON_BRIDGE_REAL_SEND_TO` stays unset unless the owner is present: it makes step 9 send one real mail.

The log carries counts, booleans and mailbox names only: no credential, address,
subject, body or fingerprint. Record the result of each step below without values.

| Step | Expected | Result |
| --- | --- | --- |
| 1. Pin capture (`Probe`, `1_pin_capture`) | a 64 hex SHA-256 of the leaf, with no login | PASS: 64 hex pin captured over IMAP STARTTLS, no login |
| 2. STARTTLS on IMAP and SMTP with the pin (`2_tls_both_protocols`) | `Verify` passes; a wrong pin fails with `certificate_changed` | PASS: SMTP and IMAP STARTTLS with the pin; a wrong pin is refused with `certificate_changed` |
| 3. List mailboxes (`3_list`) | INBOX, Drafts, Sent, Trash present | PASS: 8 mailboxes (MacBook and Mini) |
| 4. Search (`4_search`) | INBOX page returns; a subject search returns that message | PASS: INBOX page and a subject search (Mini INBOX: 20,706 messages). It once failed on the Mini because the newest message changed; it now accepts any hit with the same subject |
| 5. Fetch a message (`5_fetch`) | body and Message-ID present; reading does not set `\Seen` | PASS with a finding: Message-ID present, Seen untouched, body chars 0 because 198 of 200 Mini messages are text/html only (the HTML-to-text fallback is in the lead fetch-fixes PR) |
| 6. Fetch an attachment (`6_attachment`) | bytes read are non-zero (skipped if the account has none) | PASS on the MacBook; on the Mini some messages fail with a BODYSTRUCTURE NIL parse error, while a BODY.PEEK[] plus mime/multipart read works (3,637 decoded bytes, 0 errors across 200 messages per mailbox) |
| 7. Draft create, update, keyword (`7_draft_round_trip`) | `$moose-d-<token>` on exactly one message after update and re-select; `PERMANENTFLAGS` has `\*` | FAIL, expected: Bridge keeps no custom IMAP keywords on Drafts, so drafts are unsupported for Proton |
| 8. Dry-run send (`8_dry_run_send`) | status `would_send`, `DryRun` true, zero `SendDraft` calls | FAIL, expected: it needs a draft; the no-draft Proton send route replaces it |
| 9. Sent copy and Message-ID of a message Bridge itself sent | observed, else `unknown` | Mini, one real send via SendDraft with the owner present: Message-ID returned and preserved; Bridge Sent held exactly 1 copy (no duplicate; that SendDraft's Sent append added none is not shown; the Proton send route no longer appends, see below); arrived in Gmail in about 5 s |

## Findings

1. Bridge (Gluon) rejects `LIST "" "*" RETURN (SPECIAL-USE)` with an untagged ` BAD [Error offset=14]: expected CR`,
   which go-imap cannot parse, so `session.load` fails and every call that lists mailboxes fails. Bridge advertises no
   LIST-EXTENDED or SPECIAL-USE capability but already returns the `\Sent`, `\Drafts`, `\Trash`, `\Junk`,
   `\Archive`, `\All` attributes on a plain `LIST "" "*"`. Observed with a raw client against the same Bridge. Fixed
   in #190: request RETURN only when the server advertises SPECIAL-USE or IMAP4rev2.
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

Run once on the Mini on 2026-12-14 (result in table row 9). It submits one message through `SendDraft`, the function the approved-send path uses, when `PROTON_BRIDGE_REAL_SEND_TO` is set (recipient from the environment, never committed; the user is present). It records the Message-ID Bridge keeps and whether Sent ends up with a duplicate after about 40 s. It does NOT prove the approved-send flow: Bridge keeps no custom IMAP keywords on Drafts, so that flow is the no-draft proton send route, which has no Sent append (`SubmitRaw`) and stamps its own Message-ID. That route has not been run against a real Bridge yet.

## Mini results (recorded 2026-12-14 from the lead session)

- Body search works: raw `UID SEARCH BODY` and `SEARCH TEXT` and the provider `Search(Query{Text})` found a word that appears only in a body (`Query.Text` maps to `SEARCH TEXT`, which also matches headers).
- Mini mailbox sizes: INBOX 20,706 messages, All Mail 20,888.
- The step 9 send does NOT prove the approved-send flow; that is the no-draft Proton send route (lead, Phase 2).
