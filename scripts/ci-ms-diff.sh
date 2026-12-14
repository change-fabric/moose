#!/usr/bin/env bash
# ci-ms-diff.sh <base>: print true when the diff base...HEAD under web/ and
# test/web/ adds or removes a line mentioning microsoft. The diff goes to a file
# first so no early-exiting consumer can SIGPIPE git under pipefail. A git
# failure (no merge base, shallow clone) is an error for the caller to handle.
set -euo pipefail
base="$1"
tmp="$(mktemp)"; trap 'rm -f "$tmp"' EXIT
git diff -U0 "$base"...HEAD -- web test/web > "$tmp"
if grep -Eiq '^[+-].*microsoft' "$tmp"; then echo true; else echo false; fi
