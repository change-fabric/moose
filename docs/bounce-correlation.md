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

- Where the id lives: not on the send row. The row holds `provider_message_id`
  (the Gmail message id of the Sent copy). The RFC Message-ID is the `Message-ID`
  header of that Sent copy, read with `GetMessage` (`RFCMessageID`). A send of
  an approved draft sends the snapshot bytes as is, so the header is the one
  Gmail delivered. moose stamps its own id on a draft-less send
  (`withMessageID`).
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

Proton and Microsoft get their own sections in the phases that add their finders.
