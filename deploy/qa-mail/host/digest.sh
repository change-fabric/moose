#!/bin/sh
# Shared by scripts/qa-mail (laptop) and reconcile.sh (host): the sha256 that
# says whether the host already runs this deploy/qa-mail tree. Test files and
# the local-only dev-tls.sh are outside it, so editing them restarts nothing.
# Sourced, not run.

qa_mail_sha256() {
  if command -v sha256sum >/dev/null 2>&1; then sha256sum | cut -d' ' -f1; else shasum -a 256 | cut -d' ' -f1; fi
}

# qa_mail_files DIR: relative file list, one per line, stable order.
qa_mail_files() {
  (cd "$1" && find . -type f ! -name '*_test.sh' ! -name dev-tls.sh | sed 's|^\./||' | LC_ALL=C sort)
}

# qa_mail_digest DIR: one digest over every listed file's name and content.
qa_mail_digest() {
  dir="$1"
  qa_mail_files "$dir" | while IFS= read -r f; do
    printf '%s  %s\n' "$(qa_mail_sha256 <"$dir/$f")" "$f"
  done | qa_mail_sha256
}
