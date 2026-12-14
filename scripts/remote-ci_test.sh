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
