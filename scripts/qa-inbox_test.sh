#!/usr/bin/env bash
# Fixture test for scripts/qa-inbox pending: no network, no AWS.
set -euo pipefail
cd "$(dirname "$0")/.."
out=$(ruby scripts/qa-inbox --fixture scripts/testdata/qa-inbox/mixed.json)
expect='{"pending":2}
{"key":"[pr #147]","subject":"[pr #147] Open Gmail attachments by part id","created":"t2","cursor":"c2"}
{"key":"[question]","subject":"[resend] [question] Disconnect: hide or keep?","created":"t5","cursor":"c5"}'
if [ "$out" != "$expect" ]; then
  echo "qa-inbox pending: unexpected output" >&2
  diff <(echo "$expect") <(echo "$out") >&2 || true
  exit 1
fi
echo "qa-inbox pending: ok (acked, status, unkeyed and other-party posts skipped; resend unwrapped; case-insensitive acks)"
