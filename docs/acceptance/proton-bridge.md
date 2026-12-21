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

## Prod run through the approved-send flow (2026-12-18)

First run against prod: claude.ai, the moose-email MCP, the Lambda, the tailnet, moose-gateway on the Mini, then Bridge 3.27.2. The owner was present and approved each step by passkey.

| Step | Result |
| --- | --- |
| Connect form (`/connect/proton/connect`) | PASS: fingerprint shown, pinned on "Trust this certificate and connect"; the account lists as `proton`, status `ok` |
| Enable send | PASS: passkey approval, then `send_enabled: true` |
| Plain-text send, no-draft route (`email_request_send` with `message`) | PASS: `sent`, Message-ID `@pstaylor.net` stamped by moose; received in the Gmail INBOX of the test recipient |
| Keyword search (`email_search` text) | PASS: 10 hits with `has_more`, including body-only matches; `unread` set per hit |
| Read a message (`email_get_message`) | PASS for a multipart message; see finding 3 |
| HTML send, Google to Proton (`html` plus text alternative) | PASS: `sent`, not `sent_mismatch`, so the kill switch stayed off. Gmail kept the sent copy with no bounce; it was not yet found in the Proton INBOX when this was written |

### Findings

1. The Mini's reaper (a local launchd job that quits GUI apps) killed Bridge, so connect failed with "could not reach Proton Mail Bridge". Fix, on the Mini only: Bridge is on the reaper keep list and runs headless (`bridge --noninteractive`) under a launchd agent with `KeepAlive`.
2. Search hits from Proton carry an empty `Snippet`.
3. A text/html-only message reads as `(no text body)`: the HTML-to-text fallback does not reach the Proton read path.
4. Search finds no copy of a message the account itself sent: Sent seems not to be searched.
5. The first search, about 10 minutes after Bridge restarted, timed out (`reason: deadline`); the next one an hour later returned in time.
6. `email_request_send` with `message` was plain text only, so an HTML send from Proton was not possible. Fixed: `message` takes an optional `html`, held to the same allow-list as `email_create_draft` and needing `body` as its text alternative; moose builds multipart/alternative bytes once and the owner approves exactly those, with the text-and-HTML check on the approval page. Not yet run against Bridge.

### Finding status after the second close-out run (2026-12-19, updated 2026-12-20)

A finding resolves only when its prod check is verified in this run; a fixing PR alone never does. Checks ran 2026-12-19 around 20:33Z against prod (#235 deployed: the email Lambda changed 2026-12-18T23:22Z).

| Finding | Prod check | Status | Evidence | Gate |
| --- | --- | --- | --- | --- |
| 1. Reaper kills Bridge | Cold-Bridge restart, then search at 0, 5 and 10 min | failed | A restart test on 2026-12-19 was followed one second later by an IMAP LOGIN answered `no such user` (Bridge had not loaded the user yet); moose marked the account `needs_reauth` and never retried. All three searches returned `needs_reauth`, so the timings were NOT measured. Bridge itself stayed signed in (see Outage below). #243 retries the login; Mini runbook #236 landed | Monday checklist steps (a) and (c), owner present |
| 2. Empty search snippets | Unscoped `email_search` shows snippets | verified | 2026-12-18 after the deploy: the cursor page returned hits with snippets, including mailbox SENT | none |
| 3. HTML-only reads as `(no text body)` | `email_get_message` on an HTML-only message (a background-check email) | verified | Readable text with links (verified by the workflow run) | none |
| 4. Sent copy not searched | Search a unique Sent subject | verified | Hits include `moose Proton Bridge test send 2026-12-18` (SENT) | none |
| 5. Cold-Bridge search timeout | Unscoped search, then cold restart | warm: verified; cold: not-run | Warm, 2026-12-18 after the deploy: no timeout; the first page was empty (`partial`, `still_indexing`), the cursor page returned hits. Cold timings at 0, 5 and 10 min were not measured: every search returned `needs_reauth` | Monday checklist step (c), owner present |
| 6. No HTML send from Proton | HTML send over Bridge | not-run | Fix #233 landed; Proton INBOX copy unconfirmed; no run since | Monday checklist step (d), owner present |

### Per-PR status

Every PR below was confirmed closed-as-landed with `gh pr view` (the open ones are marked open). `verified` means a prod behavior check ran.

| PR | Behavior | Check | Status | Evidence or gate |
| --- | --- | --- | --- | --- |
| #222 | Records the first prod Proton run | docs-check | verified | landed |
| #215 | Connect picker calendar-only label | Connect page | not-run | owner-decision: needs signed-in view |
| #219 | Microsoft Sent copy found sooner | Microsoft send | not-run | Microsoft off in prod; owner-decision |
| #221 | Logo beside same-name accounts | Accounts page | not-run | owner-decision: signed-in view |
| #220 | Leave a message out of a batch | Approvals queue | not-run | test-matrix run parked; renew window |
| #191 | Outlook replies keep thread | Microsoft | not-run | Microsoft off in prod |
| #192 | Stable Outlook search id | Microsoft | not-run | Microsoft off in prod |
| #193 | Outlook recipient search | Microsoft | not-run | Microsoft off in prod |
| #223 | IMAP search covers All Mail | Unscoped search | verified (warm) | no timeout; first page empty and partial, cursor page had hits; see finding 5 |
| #224 | Snippets on Proton and IMAP | Search hit snippet | verified | finding 2 |
| #229 | Text under font-size:0 wrappers | Read HTML message | verified | finding 3 |
| #231 | Newest-first search | Cold search | not-run | cold timings not measured; Monday checklist step (c) |
| #233 | Proton HTML send | HTML send | not-run | test-matrix run parked |
| #226 | Sent means accepted, not delivered | `email_send_status` | not-run | needs a live send; window closed |
| #227 | `has_attachments` on Outlook hits | Microsoft | not-run | Microsoft off in prod |
| #228 | Long provider ids whole | Provenance view | not-run | owner-decision: approval page view |
| #230 | Toast clear of decision bar | Approval page | not-run | owner-decision: passkey page |
| #232 | Lapsed enable closes once | Enable approval | not-run | owner-decision: passkey |
| #234 | Graph coverage floor 90.8% | CI | verified | landed on green CI |
| #235 | INBOX and Sent search, partial pages | Unscoped and Sent search | verified (Sent), failed (unscoped) | findings 4 and 5 |
| #225 | `/connect` serves accounts page | Redirects, then signed-in list | verified (redirects), not-run (list) | deployed 2026-12-18: `/connect` 303 to `/connect/login`; `/connect/google?x=1` 301 to `/connect?x=1`; `/connect/` 301 to `/connect`. The signed-in accounts page content was NOT checked |
| #236 | Mini Bridge launchd runbook | `install_test.sh`, docs-check | not-run | landed 2026-12-20; no live check yet (Monday checklist) |
| #237 | Gmail bounces in `email_send_status` | Bounce tests | not-run | landed 2026-12-20; no live check yet (Monday checklist) |
| #239 | `messages` list in `email_request_send` | `TestRequestMessagesRetryResumesPartialBatchWithoutDuplicates` | not-run | landed 2026-12-20; no live check yet (Monday checklist) |
| #240 | One-link bundle approval | `bundle.select-link.test.tsx` | not-run | landed 2026-12-20; no live check yet (Monday checklist) |
| #241 | Microsoft bounce detection | `TestGraphFindBounces` | not-run | landed 2026-12-20; no live check yet (Monday checklist) |

#244 (Proton bounces) and #243 (retry a `no such user` login) also landed on 2026-12-20; neither has a live check yet (#243 has unit tests only, see Outage).

## Results 2026-12-18 to 2026-12-20

Only what was observed in logs and prod calls is recorded.

### Deploys

| When (CT) | Main at | Terraform | Checks |
| --- | --- | --- | --- |
| 2026-12-18 17:30 | b49dbd8 | 1 added (the `GET /connect` route), 4 Lambdas changed, 0 destroyed | `/healthz` 200; `/connect` 303 to `/connect/login`; `/connect/google?x=1` 301 to `/connect?x=1`; `/connect/` 301 to `/connect`. Signed-in accounts page content NOT checked |
| 2026-12-20 07:55 | 1651b59 (everything merged that morning) | 0 added, 4 Lambdas changed, 0 destroyed | `/healthz` 200; `/connect` 303 |

### Proton search after the 2026-12-18 deploy

Unscoped search did not time out. The first page was empty with status `partial`, reason `still_indexing`; the next page by cursor returned hits with snippets, including mailbox SENT. Sent-copy search is verified. An HTML-only message (a background-check email) read as readable text.

### Outage: account stuck in needs_reauth

- 2026-12-19 14:34 CT: an agent ran a cold-Bridge restart test (`launchctl kickstart` of `com.pst.proton-bridge`).
- One second later an IMAP LOGIN to Bridge was answered "no such user": Bridge had not loaded the user yet.
- moose marked the Proton account `needs_reauth` (last_error `provider_auth_failed`, search reason `reconnect_on_accounts_page`) and never retried. The gateway logs show no IMAP connection attempts after 20:34:20Z.
- Bridge itself was healthy and signed in: its event polling returned 200 OK.
- A Proton `401 Invalid access token` is also in Bridge's log at 2026-12-19 10:54 CT, before the restart, so the Proton session may have lapsed earlier. Undecided.
- Recovery needs the owner to reconnect the account on the accounts page (`/connect`).
- The cold-start timings at 0, 5 and 10 minutes were NOT measured: all three searches returned `needs_reauth`.
- Fix: #243 retries a "no such user" login 2 more times, after 5 s and 10 s, before marking `needs_reauth`. Tests: `TestLoginNoSuchUserIsRetried`, `TestLoginRetriesBoundedAndStillFailsMarksReauth`, `TestTransientFailureDoesNotStickAcrossCalls`. A stored `needs_reauth` still stays until the owner reconnects.

### Shipped, not yet verified live on Proton

#239 messages list, #240 one-link bundle (`/approve/queue?select=a,b`), #237 Gmail bounces, #244 Proton bounces, #241 Microsoft bounces (flag stays off, live behavior unverified), #233 Proton HTML send, #236 Mini launchd runbook. The Gmail-only bundle test (two plain sends between the owner's two Google accounts, subject tokens `bt-a7f3` and `bt-b4c9`) was posted but not yet approved at 08:21 CT on 2026-12-20. Result: pending.

## Monday Proton checklist (owner present)

Run in order. Record each result with counts, status and timings only, no addresses or bodies.

a. Reconnect. The owner reconnects Proton on https://moose.changefabric.org/connect. Pass: `email_list_accounts` shows the Proton account with status `ok`.
b. Warm search. Run unscoped `email_search` on the Proton account. Pass: it returns hits. Record the latency.
c. Cold Bridge, only with the owner present. Run `launchctl kickstart -k gui/$(id -u)/com.pst.proton-bridge`, then time an unscoped search at 0, 5 and 10 minutes. Pass: at 0 min any result within the tool timeout and no error; at 5 min hits in about 20 s; at 10 min hits in about 10 s. Also pass: `email_list_accounts` status stays `ok` through the restart, because #243 retries a `no such user` login.
d. Proton HTML send (#233). Send to one of the owner's two Proton-allowed addresses; the owner approves by passkey. Pass: the request ends `sent`, not `sent_mismatch`, and delivery is confirmed by searching the recipient for a unique subject token.
e. Six-message matrix. Send it as one bundle link. Pass: all six end `sent` after the owner's approval of that one link.
f. Read-only per-PR checks. For each row marked not-run above, run its check without sending anything, and update that row.

### Monday results (2026-12-21)

Bridge now runs on the owner's MacBook, not the Mini: the Mini's Bridge needed a Proton re-login with the owner away. The gateway's tailnet state moved with it, so prod still dials `moose-gateway` and no tfvars changed. The cold restart below therefore exercised the MacBook's Bridge (GUI app, not the launchd agent). Times are UTC; latencies are wall time around one tool call and include the agent's own turn.

| Step | Result | Evidence |
|---|---|---|
| a. Reconnect | pass | Reconnected through the new card Reconnect (#246, #248); `email_list_accounts` shows `ok`. |
| b. Warm search | pass, with a gap | Unscoped, no filter: hits from all three accounts. With a filter (text, subject or sender), Proton returns `partial` with reason `still_indexing` although Bridge finished syncing at 06:17; see Findings. |
| c. Cold Bridge | failed | Restart 15:35:19, IMAP up 15:35:21. 0 min: hits, `ok`, about 4.7 s. 5 min: hits, `ok`, about 6.3 s. 10 min: `error` with reason `provider_error` after about 13 s; an immediate retry returned hits. Status stayed `ok` throughout (#243 holds). Owner decides whether the 10 min error needs a fix. |
| d. Proton HTML send (#233) | pass | Ended `sent`; delivered, found by its subject token, but in the recipient's Gmail spam folder. |
| e. Six-message matrix | pass | Two plain and two HTML Gmail sends plus a Proton plain and a Proton HTML send, all on one `bundle_url` (#240) with all six `selected`; one passkey tap; all six `sent`, none `sent_mismatch`. All six found by token in the recipient mailbox; the two inbound to Proton read as text, HTML included. Also covers the Gmail one-link bundle test. |
| f. Per-PR checks | done | All 34 merge commits from #191 to #248 are in the deployed commit. 7 verified live without sign-in (served bundle and routes); 21 deployed but need a signed-in session, a send, Bridge, or the Microsoft flag; 6 are docs or tooling with no prod behavior. None failed. |

Findings from this run:

- Filtered Proton searches time out into `partial` with reason `still_indexing` long after Bridge's sync finished. The reason is misleading: the account is synced, the IMAP SEARCH is slow. A newest-first listing of one mailbox returns at once, so the gap is search with criteria over a large Bridge store.
- The Proton HTML test send landed in Gmail spam while the Proton plain send reached the inbox. Sending is correct; deliverability of Proton HTML to Gmail is the open question.
- The 10 min cold search error above.

### Owner-only items

- Rename the connector to title case, `Moose Email`.
- Reconnect Moose Calendar.
- Confirm media@proton.me for the in-product logo.
- Delete the stale Tailscale node `moose-smoke-fwd`.
- Mini reboot test with the owner present: auto-login and an unlocked keychain.
- Remove the Bridge GUI login item.
- Docker volumes decision: `moose-gobuild`, `moose-gomod` and `moose-npm` are rebuildable caches; the rest belong to other projects or are unidentified. Delete nothing.
