#!/usr/bin/env bash
# Tests for scripts/remote-ci: what the upload may carry, and the target
# allow-list in deploy/ci/remote-ci-build. Plain bash and git, no AWS.
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
fail=0
ok() { echo "ok   $1"; }
bad() { echo "FAIL $1"; fail=1; }

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
r="$tmp/repo"
mkdir -p "$r"
git -C "$r" init -q
git -C "$r" config user.email t@example.invalid
git -C "$r" config user.name t
mkdir -p "$r/sub" "$r/web/node_modules/x" "$r/deploy/compose/secrets" "$r/deploy/terraform/ci/env" "$r/ignored"
printf 'ignored/\n*.log\n' > "$r/.gitignore"
echo a > "$r/main.go"
echo b > "$r/gone.go"
echo t > "$r/.env.example"
# Tracked by mistake: the deny list still keeps these out.
echo s > "$r/sub/.env"
echo s > "$r/deploy/compose/secrets/key.json"
echo s > "$r/deploy/terraform/ci/env/ci.tfvars"
echo s > "$r/deploy/terraform/ci/backend.tf"
echo x > "$r/web/node_modules/x/index.js"
git -C "$r" add -A
git -C "$r" commit -qm init
rm "$r/gone.go"
echo changed > "$r/main.go"
echo new > "$r/new.go"
echo s > "$r/.env"
echo s > "$r/.env.local"
echo i > "$r/ignored/file.go"
echo l > "$r/debug.log"

got="$(REMOTE_CI_ROOT="$r" "$here/remote-ci" files)"
for want in .gitignore main.go new.go .env.example; do
  if grep -qxF "$want" <<<"$got"; then ok "uploads $want"; else bad "uploads $want"; fi
done
for deny in .env .env.local sub/.env gone.go ignored/file.go debug.log web/node_modules/x/index.js \
  deploy/compose/secrets/key.json deploy/terraform/ci/env/ci.tfvars deploy/terraform/ci/backend.tf; do
  if grep -qxF "$deny" <<<"$got"; then bad "never uploads $deny"; else ok "never uploads $deny"; fi
done
if grep -qE '(^|/)\.git(/|$)' <<<"$got"; then bad "never uploads .git"; else ok "never uploads .git"; fi

# The base archive: a tracked secret in the merge-base commit stays out of both
# the upload and .remote-ci/base.zip.
b="$tmp/based"
mkdir -p "$b/deploy/terraform/ci/env"
git -C "$b" init -q
git -C "$b" config user.email t@example.invalid
git -C "$b" config user.name t
echo a > "$b/main.go"
echo s > "$b/.env"
echo s > "$b/deploy/terraform/ci/env/prod.tfvars"
echo s > "$b/terraform.tfstate"
ln -s /etc/passwd "$b/outside"
ln -s main.go "$b/inside"
git -C "$b" add -A
git -C "$b" commit -qm base
git -C "$b" branch -q base
echo b > "$b/main.go"
git -C "$b" commit -qam head
zipped="$tmp/up.zip"
REMOTE_CI_ROOT="$b" REMOTE_CI_BASE=base "$here/remote-ci" pack "$zipped" 2>/dev/null
up="$(python3 -m zipfile -l "$zipped" | awk 'NR>1 {print $1}')"
mkdir -p "$tmp/x"
(cd "$tmp/x" && python3 -m zipfile -e "$zipped" .)
basel="$(python3 -m zipfile -l "$tmp/x/.remote-ci/base.zip" | awk 'NR>1 {print $1}')"
check_archive() { # name list
  local archive="$1" list="$2" deny
  if grep -qxF main.go <<<"$list"; then ok "$archive carries main.go"; else bad "$archive carries main.go"; fi
  for deny in .env deploy/terraform/ci/env/prod.tfvars terraform.tfstate outside; do
    if grep -qxF "$deny" <<<"$list"; then bad "$archive never carries $deny"; else ok "$archive never carries $deny"; fi
  done
}
check_archive upload "$up"
check_archive base "$basel"
if grep -qxF inside <<<"$up"; then ok "upload keeps an in-tree symlink"; else bad "upload keeps an in-tree symlink"; fi

# A file over the size cap stops the upload.
head -c 2048 /dev/zero > "$b/big.bin"
if REMOTE_CI_ROOT="$b" REMOTE_CI_MAX_FILE_BYTES=1024 "$here/remote-ci" files >/dev/null 2>&1; then
  bad "a file over the cap stops the upload"
else ok "a file over the cap stops the upload"; fi
rm "$b/big.bin"

# The build refuses a target the uploaded Makefile lacks.
m="$tmp/mk"
mkdir -p "$m/deploy/ci"
cp "$here/../deploy/ci/remote-ci-build" "$m/deploy/ci/"
printf 'cover:\n\t@true\n' > "$m/Makefile"
out="$(bash "$m/deploy/ci/remote-ci-build" run pre-push 2>&1 || true)"
if grep -q "no 'pre-push' target" <<<"$out"; then ok "missing make target named"; else bad "missing make target named: $out"; fi
if bash "$m/deploy/ci/remote-ci-build" run cover >/dev/null 2>&1; then ok "present make target runs"; else bad "present make target runs"; fi

# CI routing: the terraform job's path filter in ci.yml covers this root.
tf_re="$(sed -n "s/^ *terraform=\"\$(any '\(.*\)')\"$/\1/p" "$here/../.github/workflows/ci.yml")"
for p in deploy/terraform/ci/main.tf deploy/terraform/ci/tests/ci.tftest.hcl; do
  if [[ -n "$tf_re" ]] && grep -Eq "$tf_re" <<<"$p"; then ok "ci.yml terraform filter routes $p"; else bad "ci.yml terraform filter routes $p"; fi
done

check() { # name want_rc target [shard]
  set +e
  bash "$here/../deploy/ci/remote-ci-build" check "$3" "${4:-}" >/dev/null 2>&1
  local rc=$?
  set -e
  if [[ $rc -eq $2 ]]; then ok "$1"; else bad "$1: rc=$rc want $2"; fi
}
check "pre-push allowed" 0 pre-push
check "cover allowed" 0 cover
check "e2e-web allowed" 0 e2e-web
check "e2e-web-shard 2/3 allowed" 0 e2e-web-shard 2/3
check "e2e-web-shard without shard refused" 2 e2e-web-shard
check "shard past the count refused" 2 e2e-web-shard 4/3
check "shard with shell refused" 2 e2e-web-shard '1/2;id'
check "shard on another target refused" 2 cover 1/2
check "unknown target refused" 2 test
check "shell in target refused" 2 'pre-push; id'
check "empty target refused" 2 ''

exit $fail
