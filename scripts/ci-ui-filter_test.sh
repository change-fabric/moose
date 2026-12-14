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
