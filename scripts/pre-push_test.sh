#!/usr/bin/env bash
# Checks the path-to-spec mapping in scripts/pre-push. No Docker, no network.
set -euo pipefail
cd "$(dirname "$0")/.."
fail=0

expect() {
  local want="$1"; shift
  local got
  got="$(./scripts/pre-push --specs "$@" | tr '\n' ' ' | sed 's/ $//')"
  if [[ "$got" != "$want" ]]; then
    echo "pre-push --specs $*: want '$want', got '$got'" >&2
    fail=1
  fi
}

expect "approvals.spec.ts layout.spec.ts routes.spec.ts send.spec.ts" internal/approver/history.go
expect "approvals.spec.ts layout.spec.ts routes.spec.ts send.spec.ts" web/src/approvals/RowList.tsx
expect "accounts.spec.ts connect-oauth.spec.ts enable-send.spec.ts forms.errors.spec.ts" web/src/accounts/Accounts.tsx
expect "keyboard.spec.ts" test/web/keyboard.spec.ts
expect "all" web/src/approvals/RowList.tsx web/src/shell/Shell.tsx
expect "all" test/web/fixture/app.go
expect "" internal/webui/app/assets/index.js
expect "" README.md internal/drive/drive.go test/web/deployed/x.deployed.spec.ts
expect "connect-oauth.spec.ts signin.spec.ts" internal/oauthas/server.go internal/auth/pat.go

[[ "$fail" == 0 ]] && echo "pre-push mapping: ok"
exit "$fail"
