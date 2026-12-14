#!/usr/bin/env bash
# Print the repo-relative directories of every package of this module that the
# web e2e fixture and the a11y jobs build or test. Derived from the real
# dependency graph, so it cannot drift from the code. GO defaults to go.
set -euo pipefail
GO="${GO:-go}"
mod="$(sed -n 's/^module //p' go.mod)"
$GO list -deps -test -f '{{.ImportPath}}' \
  ./test/web/fixture ./cmd/moose-approver ./internal/approver ./internal/accounts/connect ./internal/oauthas \
  | grep -E "^$mod(/|\$)" | sed -E "s|^$mod/?||; s|\\.test\$||; s| \\[.*||; s|_test\$||" | sort -u | sed 's|^$|.|'
