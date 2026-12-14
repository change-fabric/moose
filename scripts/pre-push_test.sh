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

# Changed paths: a bad base fails loudly; renames, deletes and spaces survive.
repo="$tmp/repo"
mkdir -p "$repo/scripts"
cp scripts/pre-push "$repo/scripts/"
git -C "$repo" init -q -b main
git -C "$repo" -c user.name=t -c user.email=t@t commit -q --allow-empty -m base
changed_fails() {
  local why="$1"; shift
  if out="$(cd "$repo" && env "$@" ./scripts/pre-push --changed 2>&1)"; then
    echo "--changed ($why): want failure, got success: $out" >&2; fail=1
  elif [[ "$out" != *"pre-push: "* ]]; then
    echo "--changed ($why): no clear message: $out" >&2; fail=1
  fi
}
changed_fails "missing origin/main" PRE_PUSH_BASE=origin/main
changed_fails "invalid base ref" PRE_PUSH_BASE=no-such-ref
git -C "$repo" checkout -q --orphan lone
git -C "$repo" -c user.name=t -c user.email=t@t commit -q --allow-empty -m lone
changed_fails "no merge base" PRE_PUSH_BASE=main
git -C "$repo" checkout -q main
mkdir -p "$repo/web/src" "$repo/test/web"
echo a >"$repo/web/src/old name.ts"; echo b >"$repo/gone.txt"
git -C "$repo" add -A
git -C "$repo" -c user.name=t -c user.email=t@t commit -q -m files
git -C "$repo" branch base
git -C "$repo" mv "web/src/old name.ts" "test/web/new name.spec.ts"
git -C "$repo" rm -q gone.txt
git -C "$repo" -c user.name=t -c user.email=t@t commit -q -m change
git -C "$repo" checkout -q --detach
echo x >"$repo/untracked file.txt"
got="$(cd "$repo" && PRE_PUSH_BASE=base ./scripts/pre-push --changed | tr '\n' '|')"
want="gone.txt|test/web/new name.spec.ts|untracked file.txt|web/src/old name.ts|"
[[ "$got" == "$want" ]] || { echo "--changed: want '$want', got '$got'" >&2; fail=1; }
got="$(cd "$repo" && PRE_PUSH_BASE=HEAD ./scripts/pre-push --changed | tr '\n' '|')"
[[ "$got" == "untracked file.txt|" ]] || { echo "--changed (no commits ahead): got '$got'" >&2; fail=1; }
expect "new name.spec.ts" "test/web/new name.spec.ts"

[[ "$fail" == 0 ]] && echo "pre-push mapping, install guard and changed paths: ok"
exit "$fail"
