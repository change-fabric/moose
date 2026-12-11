#!/usr/bin/env bash
# Fixture tests for tfplan-guard.sh.
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
fx="$here/testdata/tfplan"
fail=0
expect() { # name want_rc fixture
  set +e; "$here/tfplan-guard.sh" "$fx/$3" >/dev/null 2>&1; rc=$?; set -e
  if [[ $rc -ne $2 ]]; then echo "FAIL $1: rc=$rc want $2"; fail=1; else echo "ok   $1"; fi
}
expect "clean moves pass" 0 clean.json
expect "send-live flipped to false is rejected" 1 send-live-false.json
expect "replace is rejected" 1 replace.json
exit $fail
