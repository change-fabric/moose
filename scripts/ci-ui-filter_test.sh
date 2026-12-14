#!/usr/bin/env bash
# Local test: GO=./scripts/go bash scripts/ci-ui-filter_test.sh
set -euo pipefail
cd "$(dirname "$0")/.."
t="$(mktemp -d)"; trap 'rm -rf "$t"' EXIT
GO="${GO:-./scripts/go}" bash scripts/ci-ui-dirs.sh > "$t/dirs"
wc -l < "$t/dirs"
check() { printf '%s\n' "$2" > "$t/f"; got="$(bash scripts/ci-ui-filter.sh "$t/f" "$t/dirs")"; [ "$got" = "$1" ] && echo "ok $1 $2" || { echo "FAIL want $1 got $got: $2"; exit 1; }; }
check true internal/workspace/session/session.go
check true internal/webui/x.go
check true web/src/a.ts
check false docs/email-tenant.md
check false deploy/terraform/email/main.tf

# A dir name with regex characters must not over-match.
printf 'a.b\n' > "$t/d2"; printf 'aXb/x.go\n' > "$t/f"
[ "$(bash scripts/ci-ui-filter.sh "$t/f" "$t/d2")" = false ] && echo "ok literal dir match"

# Large diff, microsoft line near the start: must still read true (no SIGPIPE).
r="$t/repo"; mkdir -p "$r/web" && cd "$r"
git init -q . && git -c user.name=t -c user.email=t@t commit -q --allow-empty -m base && base="$(git rev-parse HEAD)"
echo 'const microsoft = 1' > web/a.ts
seq 1 400000 > web/big.txt
git add -A && git -c user.name=t -c user.email=t@t commit -qm big
[ "$(bash "$OLDPWD/scripts/ci-ms-diff.sh" "$base")" = true ] && echo "ok large diff, early microsoft match"
git -c user.name=t -c user.email=t@t commit -q --allow-empty -m e
[ "$(bash "$OLDPWD/scripts/ci-ms-diff.sh" HEAD~1)" = false ] && echo "ok empty diff"
if bash "$OLDPWD/scripts/ci-ms-diff.sh" nonexistent 2>/dev/null; then echo "FAIL bad base should error"; exit 1; else echo "ok bad base errors (workflow fails open)"; fi
