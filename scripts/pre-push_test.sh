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

expect "approvals.spec.ts bulk-review.spec.ts history-trust.spec.ts history.spec.ts layout.spec.ts routes.spec.ts send.spec.ts" internal/approver/history.go
expect "approvals.spec.ts bulk-review.spec.ts history-trust.spec.ts history.spec.ts layout.spec.ts routes.spec.ts send.spec.ts" web/src/approvals/RowList.tsx
expect "approvals.spec.ts bulk-review.spec.ts history-trust.spec.ts history.spec.ts layout.spec.ts routes.spec.ts send.spec.ts" web/src/approvals/BulkReview.tsx
expect "approvals.spec.ts bulk-review.spec.ts history-trust.spec.ts history.spec.ts layout.spec.ts routes.spec.ts send.spec.ts" web/src/approvals/useHistory.ts
expect "approvals.spec.ts bulk-review.spec.ts history-trust.spec.ts history.spec.ts layout.spec.ts routes.spec.ts send.spec.ts" web/src/approvals/searchIndex.ts
expect "accounts.spec.ts connect-oauth.spec.ts enable-send.spec.ts forms.errors.spec.ts" web/src/accounts/Accounts.tsx
expect "keyboard.spec.ts" test/web/keyboard.spec.ts
expect "all" web/src/approvals/RowList.tsx web/src/shell/Shell.tsx
expect "all" test/web/fixture/app.go
expect "" internal/webui/app/assets/index.js
expect "" README.md internal/drive/drive.go test/web/deployed/x.deployed.spec.ts
expect "connect-oauth.spec.ts signin.spec.ts" internal/oauthas/server.go internal/auth/pat.go

# Dependency install guard: missing, matching and stale lockfile markers.
tmp="$(mktemp -d)"; trap 'rm -rf "$tmp"' EXIT
echo '{"v":1}' >"$tmp/package-lock.json"
install_want() {
  local got; got="$(./scripts/pre-push --needs-install "$tmp")"
  [[ "$got" == "$1" ]] || { echo "needs-install ($2): want $1, got $got" >&2; fail=1; }
}
install_want yes "no node_modules"
mkdir "$tmp/node_modules"
install_want yes "no marker"
git hash-object "$tmp/package-lock.json" >"$tmp/node_modules/.pre-push-lock"
install_want no "marker matches"
echo '{"v":2}' >"$tmp/package-lock.json"
install_want yes "lockfile changed"

[[ "$fail" == 0 ]] && echo "pre-push mapping and install guard: ok"
exit "$fail"
