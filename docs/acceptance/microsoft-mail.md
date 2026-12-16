# Microsoft mail acceptance run

Owner: Conner, on his own moose deployment in his own AWS account, with his own
Entra app and Google OAuth client. This is an external acceptance gate. It does
not block the redesign release: the provider picker, the accounts workspace and
the approvals workspace ship with Microsoft present but off, and are tested with
fake adapters in CI (`TestCatalogFollowsRegistry`, `TestCatalogMicrosoftStates`).

Status: NOT RUN. Patrick's production keeps `email.microsoft.enabled` false.
Turning it on anywhere shared is its own PR, after this file shows every step
passed on both account types. Conner's fixes arrive as ordinary PRs under the
AGENTS.md merge bar.

Run against isolated test mailboxes (one work or school Microsoft tenant, one
Outlook.com, one Google as control), in a non-prod stage or locally with
`make up`. Set `email.microsoft.enabled=true` and `email.send.live=true` for the
run only, then restore `email.send.live=false`.

Record one block per run: date, accounts (redacted), commit, and the result of
each step.

| Step | Expected | Work/school | Outlook.com | Google (control) |
| --- | --- | --- | --- | --- |
| 1. Enable flags for the run | `enabled=true`, `live=true`; the picker shows Microsoft active | not run | not run | not run |
| 2. Connect; `email_search` (with `text` and by `subject` only), `email_get_thread`, `email_get_attachment` | each returns data; both searches give the same message the same id | not run | not run | not run |
| 3. `email_create_draft`, `email_update_draft` (id unchanged), `email_request_send` to a second test mailbox, passkey approval | ledger claimed, dispatching, submitted, sent; recipient copy has the approved From, recipients, subject and body | not run | not run | not run |
| 4. Send with send disabled | rejected with `send_disabled` | not run | not run | not run |
| 5. Admin consent | a work tenant that has not approved moose shows "Your organization needs to approve moose" with the admin consent link; after an administrator approves, connect succeeds | not run | n/a | n/a |
| 6. Tenant kind | the account row says work or school versus personal correctly | not run | not run | n/a |
| 7. ReadOnly send state | an account stored read only shows send as read only, and write tools answer `unsupported_for_provider` | not run | not run | n/a |
| 8. Calendar grant | grant adds the calendar scopes (personal: `Calendars.ReadWrite` only); events list; an invite needs passkey approval | not run | not run | not run |
| 9. Reconnect | revoking the grant at Microsoft shows Reconnect, and reconnecting the same mailbox restores it; a different mailbox is refused | not run | not run | not run |
| 10. Restore `email.send.live=false` | flag restored | not run | not run | not run |

The `send-correlation` row in `docs/microsoft-graph-spike.md` must also be
VERIFIED on both account types before Microsoft is enabled on a shared
deployment.
