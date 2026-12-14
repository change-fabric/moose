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

all=""
for f in test/web/*.spec.ts; do [[ "$f" == */screens.spec.ts ]] || all+="${f#test/web/} "; done
all="${all% }"
for p in internal/approver/enroll.go internal/approver/webauthn/x.go web/src/approvals/BulkReview.tsx \
  web/src/accounts/Accounts.tsx web/src/shell/Shell.tsx internal/accounts/connect/x.go internal/oauthas/x.go \
  internal/auth/pat.go internal/workspace/session/x.go internal/email/sendflow/x.go internal/webui/app/x.js \
  cmd/moose-email/main.go test/web/lib.ts test/web/states.ts test/web/fixture/app.go test/web/playwright.config.ts; do
  expect "$all" "$p"
done
expect "keyboard.spec.ts" test/web/keyboard.spec.ts
expect "" test/web/screens.spec.ts
expect "" README.md internal/drive/drive.go cmd/moose-drive/main.go test/web/deployed/x.deployed.spec.ts docs/x.md

# Completeness: every spec is reachable from some path or excluded with a reason.
reach=" $(./scripts/pre-push --specs internal/approver/x.go | tr '\n' ' ') "
while IFS= read -r e; do
  [[ "$e" == *": "?* ]] || { echo "excluded spec without a reason: $e" >&2; fail=1; }
  reach+="${e%%:*} "
done < <(./scripts/pre-push --excluded)
for f in test/web/*.spec.ts; do
  n="${f#test/web/}"
  [[ "$reach" == *" $n "* ]] || { echo "spec neither mapped nor excluded: $n" >&2; fail=1; }
done
for n in signin.spec.ts real-passkey.spec.ts; do
  [[ "$(./scripts/pre-push --specs internal/approver/enroll.go)" == *"$n"* ]] ||
    { echo "internal/approver does not run $n" >&2; fail=1; }
done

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

# --project is variadic in Playwright, so no spec path may follow a bare
# --project; each project is one --project=NAME token and specs keep one argv
# each, including names with spaces.
args="$(cd "$repo" && ./scripts/pre-push --e2e-args send.spec.ts "new name.spec.ts")"
want=$'send.spec.ts\nnew name.spec.ts\n--project=chromium-google\n--project=chromium-microsoft'
[[ "$args" == "$want" ]] || { echo "e2e_args: want '$want', got '$args'" >&2; fail=1; }
if grep -qx -- '--project' <<<"$args"; then echo "e2e_args: bare --project" >&2; fail=1; fi
args="$(cd "$repo" && ./scripts/pre-push --e2e-args)"
[[ "$args" == $'--project=chromium-google\n--project=chromium-microsoft' ]] ||
  { echo "e2e_args (no specs): got '$args'" >&2; fail=1; }
# The Makefile layer must not emit a bare --project either.
if grep -n 'addprefix --project ' Makefile >&2; then echo "Makefile: bare --project" >&2; fail=1; fi

[[ "$fail" == 0 ]] && echo "pre-push mapping, install guard and changed paths: ok"
exit "$fail"
