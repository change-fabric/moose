#!/usr/bin/env bash
# Every variable without a default in the email root's variables.tf must appear
# in both env/prod.tfvars.example and env/qa.tfvars.example.
set -euo pipefail
root="${1:-$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)/deploy/terraform/email}"

required=$(awk '
  /^variable "/ { name=$2; gsub(/"/,"",name); has_default=0; inblk=1; next }
  inblk && /^  default[ \t]*=/ { has_default=1 }
  inblk && /^}/ { if (!has_default) print name; inblk=0 }
' "$root/variables.tf")

rc=0
for f in prod qa; do
  file="$root/env/$f.tfvars.example"
  [[ -f "$file" ]] || { echo "missing $file" >&2; rc=1; continue; }
  # Examples are copied by every deployer: no project's own domain belongs in them.
  if grep -q -i 'changefabric\.org' "$file"; then
    echo "$file: names changefabric.org; use example.com placeholders" >&2
    rc=1
  fi
  for v in $required; do
    if ! grep -Eq "^[[:space:]]*$v[[:space:]]*=" "$file"; then
      echo "$file: required variable $v is not set" >&2
      rc=1
    fi
  done
done
[[ $rc -eq 0 ]] && echo "tfvars-check: ok ($(echo $required | wc -w | tr -d ' ') required variables)"
exit $rc
