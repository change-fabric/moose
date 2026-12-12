#!/usr/bin/env bash
# Fixture test for scripts/qa-inbox pending: no network, no AWS.
set -euo pipefail
cd "$(dirname "$0")/.."
export MOOSE_QA_PEER=partner
out=$(ruby scripts/qa-inbox --fixture scripts/testdata/qa-inbox/mixed.json)
expect='{"pending":3}
{"key":"[pr #147]","subject":"[pr #147] Open Gmail attachments by part id","created":"t2","cursor":"c2"}
{"key":"[question] Disconnect: hide or keep?","subject":"[resend] [question] Disconnect: hide or keep?","created":"t5","cursor":"c5"}
{"key":"[question] Which region for QA?","subject":"[question] Which region for QA?","created":"t10","cursor":"c10"}'
if [ "$out" != "$expect" ]; then
  echo "qa-inbox pending: unexpected output" >&2
  diff <(echo "$expect") <(echo "$out") >&2 || true
  exit 1
fi
echo "qa-inbox pending: ok (acked, status, unkeyed and other-party posts skipped; resend matches its original; acks case-insensitive; two questions stay distinct; acks from other parties ignored)"

# ack posts "ack <key>" with the note to the peer's role as party patrick.
record=$(mktemp)
QA_INBOX_CLIENT=scripts/testdata/qa-inbox/stub-client.rb QA_INBOX_RECORD="$record" CF_INBOX_SECRET=test-only \
  ruby scripts/qa-inbox ack '[issue #133]' --note 'merged in #147' >/dev/null
got=$(cat "$record"); rm -f "$record"
want='{"method":"POST","path":"messages/PARTNER","body":{"subject":"ack [issue #133]","body":"merged in #147"},"party":"patrick"}'
if [ "$got" != "$want" ]; then
  echo "qa-inbox ack: unexpected request: $got" >&2
  exit 1
fi
# ack refuses a key without brackets.
if QA_INBOX_CLIENT=scripts/testdata/qa-inbox/stub-client.rb QA_INBOX_RECORD=/dev/null CF_INBOX_SECRET=test-only \
  ruby scripts/qa-inbox ack 'issue 133' 2>/dev/null; then
  echo "qa-inbox ack: accepted an unbracketed key" >&2
  exit 1
fi
echo "qa-inbox ack: ok (posts ack [key] with note to the peer's role as patrick; rejects unbracketed keys)"

# no default peer: without MOOSE_QA_PEER the script refuses, so no one is named in the repo.
if env -u MOOSE_QA_PEER ruby scripts/qa-inbox --fixture scripts/testdata/qa-inbox/mixed.json 2>/dev/null; then
  echo "qa-inbox: ran without MOOSE_QA_PEER" >&2
  exit 1
fi
echo "qa-inbox peer: ok (refuses without MOOSE_QA_PEER)"
