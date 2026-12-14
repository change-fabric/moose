#!/usr/bin/env bash
# ci-ui-filter.sh <changed-files-file> <dirs-file>: print true when any changed
# file is in the fixed UI paths or under a package directory in <dirs-file>.
# Pure bash loops: no pipes, so no SIGPIPE or pipefail surprises.
set -euo pipefail
files="$1"; dirs="$2"
fixed='^(\.github/|Makefile$|go\.mod$|go\.sum$|scripts/|web/|test/web/|internal/webui/|cmd/)'
if grep -Eq "$fixed" "$files"; then echo true; exit 0; fi
while IFS= read -r f; do
  while IFS= read -r d; do
    if [ -z "$d" ] || [ "$d" = . ]; then continue; fi
    case "$f" in "$d"/*) echo true; exit 0 ;; esac
  done < "$dirs"
done < "$files"
echo false
