#!/usr/bin/env bash
# ci-ui-filter.sh <changed-files-file> <dirs-file>: print true when any changed
# file is in the fixed UI paths or under a package directory in <dirs-file>.
set -euo pipefail
files="$1"; dirs="$2"
fixed='^(\.github/|Makefile$|go\.mod$|go\.sum$|scripts/|web/|test/web/|internal/webui/|cmd/)'
if grep -Eq "$fixed" "$files"; then echo true; exit 0; fi
while IFS= read -r d; do
  [ "$d" = . ] && continue
  if grep -q "^$d/" "$files"; then echo true; exit 0; fi
done < "$dirs"
echo false
