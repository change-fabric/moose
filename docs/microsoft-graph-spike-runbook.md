# Microsoft Graph spike runbook

The findings table lives in `docs/microsoft-graph-spike.md` on the calendar stack
branches; this runbook covers the tool that produces the evidence for it.

## Running the spike

The account owner runs this against their own mailbox. It sends mail and
calendar invitations to one address only: the `-attendee` address.

```sh
./scripts/go run -tags spike ./cmd/moose-graph-spike -account-type msa -attendee <addr>
```

- Sign-in is the OAuth 2.0 device code flow against `/common` (Entra app
  `7303d1a4-ad05-4858-bba0-f6886af9206c`, public client flows on). No redirect
  URI and no secret. The tool prints a URL and a code; open the URL in any
  browser, enter the code and sign in. It polls until you finish.
- Run it from a terminal. `scripts/go` keeps stdin attached and adds a TTY when
  both ends are terminals, and runs the container with `--network host`.
- Tokens stay in memory. Nothing token-shaped is printed or written.
- Evidence goes to `internal/email/graph/testdata/spike/msa/` (change with
  `-out`): one `<row>.json` per probe plus `findings.json`. A markdown table of
  results is printed to stdout at the end. Addresses are replaced with
  `user@example.com` (the account), `attendee@example.com` (the attendee) or
  `other@example.com` (anyone else); display names, subjects and bodies not
  written by the spike are replaced; message ids get stable placeholders.
  Review the files before committing them.
- For a work or school account use `-account-type work -out internal/email/graph/testdata/spike/work`.
- `-list` prints the probe rows; `-only row1,row2` runs a subset.

What reaches the attendee in a full run: three messages from `send-correlation`
(one single, two identical twins), one Bcc copy from `sent-copy-fields`, and for
`calendar-preconditions` one invitation followed by one cancellation. If the
attendee also gets an update between those two, a stale-etag write leaked
through; record that against the row.

Everything the spike creates (drafts, sent copies, March 2027 test events) is
deleted at the end of the run, including after Ctrl-C between probes.
