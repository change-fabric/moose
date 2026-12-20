# Bounce correlation

How `email_send_status` ties a delivery-failure notice back to a sent message,
per provider. moose keeps no copy of mail: the sent RFC 5322 Message-ID is read
from the provider on demand, never stored on the send row.

The judge is `internal/email/bounce` (`Evaluate`). A notice is a bounce only
when all of these hold:

1. It is a `multipart/report; report-type=delivery-status`, or it comes from a
   mailer-daemon or postmaster address and carries a text bounce (below).
2. The original Message-ID, taken from the report's `message/rfc822` or
   `text/rfc822-headers` part, equals the sent message's id (angle brackets
   ignored). For a text bounce, the id must sit alone on a `Message-ID:` header
   line of the quoted original, and the text must carry a `5.x.x` code. An id
   mentioned in prose never counts.
3. The notice's Date is not before the send time.
4. `Action: failed` with a `5.x.x` status where one is supplied.

`delayed` (`Action: delayed` or `4.x.x`) is a separate state and never a bounce;
`delivered`, `relayed` and `expanded` prove nothing and are ignored.

## Gmail

- Where the id lives: on the send row. For Proton `provider_message_id` is the
  RFC Message-ID the SMTP submit carried (not an IMAP id), so the status read
  hands it to `FindBounces` as is. Gmail and Graph store their own ids and the
  status read first gets the Message-ID from the Sent copy (`RFCMessageID`).
  Nothing new is stored.
- How the notice refers back: Gmail's Mail Delivery Subsystem
  (`mailer-daemon@googlemail.com`) sends a `multipart/report` whose
  `message/rfc822` (or `text/rfc822-headers`) part quotes the original headers,
  including `Message-ID`. The recipient, `Action`, `Status` and
  `Diagnostic-Code` come from the `message/delivery-status` part.
- Search: `FindBounces` in `internal/email/gmail` lists
  `from:(mailer-daemon OR postmaster) newer_than:<n>d` and reads each notice raw.
  Read-only, under the scopes the account already holds.
- Window: a status read looks for 7 days after the send; later reads keep the
  plain "accepted, not delivered" answer.
- Fixtures: `internal/email/bounce/testdata/` (`gmail_dsn.eml`, `postfix_dsn.eml`,
  `exchange_ndr.eml`, `text_bounce.eml`, and one per non-bounce state). They are
  written to the formats Gmail, Postfix and Exchange document; they are not
  captured from a live account.

## Proton

- Where the id lives: not on the send row. The row holds `provider_message_id`
  (the Bridge IMAP id of the Sent copy, `box.validity.uid`). The RFC Message-ID
  is the `Message-ID` header of that copy, read with `GetMessage`
  (`RFCMessageID`). Bridge keeps the header the SMTP submit carried, so it is
  recoverable and nothing new is stored.
- How the notice refers back: the receiving server's notice (mailer-daemon or
  postmaster) lands in INBOX as a `multipart/report` quoting the original
  headers, judged by the same `bounce.Evaluate` rules as Gmail.
- Search: `FindBounces` in `internal/email/smtpimap` runs IMAP SEARCH on
  `FROM mailer-daemon` OR `FROM postmaster` with `SINCE` over INBOX, newest
  first, at most 50 notices, each read whole with `BODY.PEEK[]` so `\Seen`
  is untouched. Read-only.
- Window: the same 7 days as Gmail.
- Fixtures: the shared `internal/email/bounce/testdata/` files, appended to the
  fake IMAP server. No live bounce was provoked; a bad address is never mailed
  to produce one.

## Microsoft

- Where the id lives: not on the send row. The row holds `provider_message_id`
  (the Graph ImmutableId of the Sent Items copy). The RFC Message-ID is that
  copy's `internetMessageId`, read with `GetMessage` (`RFCMessageID`). The send
  moves the staging draft to Sent Items, so the copy keeps the id the draft had
  (spike row `send-correlation`). Recoverable, nothing new is stored.
- How the notice refers back: Exchange sends an NDR from postmaster (or a
  remote server sends a mailer-daemon notice) to the Inbox, as a
  `multipart/report` quoting the original headers, judged by the same
  `bounce.Evaluate` rules.
- Search: `FindBounces` in `internal/email/graph` runs three read-only searches
  over the Inbox since the send: subject `Undeliverable` (a `$filter`), and
  sender `postmaster` or `mailer-daemon` (KQL). Hits are de-duplicated, capped at
  50, and each is read whole with `/$value`. Read-only.
- Window: the same 7 days as Gmail.
- Fixtures: the shared `internal/email/bounce/testdata/` files (`exchange_ndr.eml`
  among them), served by a fake Graph in `TestGraphFindBounces`. They are not
  captured from a live account. `email.microsoft.enabled` stays off, so the live
  behavior is UNVERIFIED (`docs/microsoft-graph-spike.md`, row `bounce-ndr`).
