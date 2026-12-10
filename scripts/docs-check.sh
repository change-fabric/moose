#!/bin/sh
# Checks the claims AGENTS.md, PRINCIPLES.md and docs/email-tenant.md make.
#   Enforcer: <file>_test.go <TestName>  the named Go test must exist (CI runs it)
#   Advisory: <path>                     the path must exist; review enforces it
# Every principle needs at least one of the two. Exits 1 on the first miss list.
set -u
cd "$(dirname "$0")/.." || exit 1
fail=0
miss() { echo "docs-check: $*" >&2; fail=1; }

awk '
  /^## / { if (name != "" && !seen) print name; name = substr($0, 4); seen = 0; next }
  /^(Enforcer|Advisory): / { seen = 1 }
  END { if (name != "" && !seen) print name }
' PRINCIPLES.md | while IFS= read -r p; do echo "docs-check: principle without enforcer: $p" >&2; echo x; done | grep -q x && fail=1

while read -r kind path test; do
  [ -e "$path" ] || { miss "$kind path missing: $path"; continue; }
  if [ "$kind" = "Enforcer:" ]; then
    case "$path" in *_test.go) ;; *) miss "Enforcer is not a _test.go file: $path"; continue ;; esac
    [ -n "$test" ] || { miss "Enforcer names no test: $path"; continue; }
    grep -q "^func $test(t \*testing.T)" "$path" || miss "test $test not in $path"
  fi
done <<LIST
$(grep -E '^(Enforcer|Advisory): ' PRINCIPLES.md)
LIST

tenant=docs/email-tenant.md
for h in '## 1. Google OAuth client' '## 2. Microsoft Entra app (optional)' \
  '### Rotate the Microsoft client secret' '## 3. Terraform inputs' \
  '## 4. Build, plan, apply' '## 5. Secrets, passkey, connectors' \
  '## 6. Turning on sending' '## Operating it'; do
  grep -qxF "$h" "$tenant" || miss "$tenant lacks heading: $h"
done
for c in 'google_redirect_uri' '/connect/microsoft/callback' \
  'output -raw microsoft_oauth_secret_put' 'output -raw google_oauth_secret_put' \
  'backend.tf.example' 'env/prod.tfvars.example' \
  'make lambda-email lambda-calendar lambda-approver lambda-sweeper tf-validate'; do
  grep -qF "$c" "$tenant" || miss "$tenant lacks command: $c"
done

if git grep -n 'graph-spike-runbook' -- . ':!scripts/docs-check.sh' >/dev/null; then miss "a file still links the deleted graph-spike-runbook"; fi
grep -q '](docs/email-tenant.md)' README.md || miss "README.md does not link docs/email-tenant.md"

tfv="$(sed -n 's/.*required_version *= *">= *\([0-9.]*\)".*/\1/p' deploy/terraform/email/versions.tf)"
if ! grep -q "Terraform $tfv or later" docs/email-tenant.md; then miss "docs/email-tenant.md must say Terraform $tfv or later (versions.tf)"; fi
[ "$fail" = 0 ] && echo "docs-check: ok"
exit "$fail"
