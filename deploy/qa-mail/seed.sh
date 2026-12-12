#!/usr/bin/env bash
# Create alice@qa.test and bob@qa.test (idempotent). Passwords come from
# QA_MAIL_ALICE_PASSWORD and QA_MAIL_BOB_PASSWORD in the environment, never argv.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")"

: "${QA_MAIL_ALICE_PASSWORD:?set QA_MAIL_ALICE_PASSWORD}"
: "${QA_MAIL_BOB_PASSWORD:?set QA_MAIL_BOB_PASSWORD}"

compose=(docker compose -f compose.yaml)
# Compose parses the file even for exec; the tls dir is only a mount source.
export QA_MAIL_TLS_DIR="${QA_MAIL_TLS_DIR:-$PWD/../../dist/qa-mail/tls}"

seed_one() {
  local addr="$1" pass="$2"
  if "${compose[@]}" exec -T maddy maddy creds list 2>/dev/null | grep -qx "$addr"; then
    # Rotate the password so a re-run with new credentials takes effect.
    "${compose[@]}" exec -T maddy maddy creds remove -y "$addr" >/dev/null
  fi
  printf '%s\n' "$pass" | "${compose[@]}" exec -T maddy maddy creds create "$addr" >/dev/null 2>&1 \
    || { echo "creds create failed for $addr" >&2; return 1; }
  if ! "${compose[@]}" exec -T maddy maddy imap-acct list 2>/dev/null | grep -qx "$addr"; then
    "${compose[@]}" exec -T maddy maddy imap-acct create "$addr" >/dev/null
  fi
}

seed_one alice@qa.test "$QA_MAIL_ALICE_PASSWORD"
seed_one bob@qa.test "$QA_MAIL_BOB_PASSWORD"
echo "seeded alice@qa.test and bob@qa.test"
