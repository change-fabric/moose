#!/bin/sh
# Digest-change acceptance for reconcile.sh with stubbed systemctl: an unchanged
# digest does nothing, a changed maddy.conf restarts the service exactly once,
# a changed host script alone installs without a restart, a bad digest is
# refused. Runs in an alpine container (make qa-mail-host-test).
set -eu
here="$(cd "$(dirname "$0")" && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/bin" "$tmp/tls"
cat > "$tmp/bin/systemctl" <<SH
#!/bin/sh
echo "\$*" >> "$tmp/systemctl.log"
[ ! -e "$tmp/fail-restart" ] || [ "\$1" != restart ] || exit 1
SH
chmod +x "$tmp/bin/systemctl"
PATH="$tmp/bin:$PATH"
export QA_MAIL_ROOT="$tmp/opt/qa-mail" QA_MAIL_SBIN="$tmp/sbin" QA_MAIL_DROPIN="$tmp/dropin" QA_MAIL_TLS="$tmp/tls"
mkdir -p "$tmp/opt"
: > "$tmp/tls/fullchain.pem"

. "$here/digest.sh"
src="$tmp/src"
cp -a "$here/.." "$src"
rm -f "$src/dev-tls.sh"

fail=0
check() { if [ "$2" = "$3" ]; then echo "ok   $1"; else echo "FAIL $1: want '$3' got '$2'" >&2; fail=1; fi; }
restarts() { grep -c '^restart qa-mail.service$' "$tmp/systemctl.log" 2>/dev/null || true; }
reconcile() { sh "$here/reconcile.sh" "$(qa_mail_digest "$src")" "$src" >/dev/null; }

: > "$tmp/systemctl.log"
reconcile
check "first apply writes VERSION" "$(cat "$QA_MAIL_ROOT/VERSION")" "$(qa_mail_digest "$src")"
check "first apply installs the idle script" "$([ -x "$QA_MAIL_SBIN/qa-mail-idle" ] && echo yes)" yes
check "first apply restarts once (compose and maddy.conf are new)" "$(restarts)" 1
check "the idle timer drop-in starts from its own activation" "$(grep -c "^OnActiveSec=1min" "$QA_MAIL_ROOT/host/qa-mail-idle-1min.conf")" 1

: > "$tmp/systemctl.log"
reconcile
check "same digest does nothing" "$(wc -c < "$tmp/systemctl.log" | tr -d ' ')" 0

echo "# marker" >> "$src/maddy.conf"
: > "$tmp/systemctl.log"
reconcile
check "maddy.conf change updates VERSION" "$(cat "$QA_MAIL_ROOT/VERSION")" "$(qa_mail_digest "$src")"
check "maddy.conf change restarts once" "$(restarts)" 1
check "maddy.conf change lands on the host" "$(tail -1 "$QA_MAIL_ROOT/maddy.conf")" "# marker"

: > "$tmp/systemctl.log"
reconcile
check "rerun with no change does not restart" "$(restarts)" 0

echo "# touched" >> "$src/seed.sh"
: > "$tmp/systemctl.log"
reconcile
check "seed.sh change alone does not restart" "$(restarts)" 0

: > "$tmp/systemctl.log"
if sh "$here/reconcile.sh" "0000" "$src" >/dev/null 2>&1; then
  check "wrong digest is refused" accepted refused
else
  check "wrong digest is refused" refused refused
fi
rm -f "$tmp/tls/fullchain.pem"
echo "# again" >> "$src/maddy.conf"
: > "$tmp/systemctl.log"
reconcile
check "no certificate yet means no restart" "$(restarts)" 0

# A restart that fails leaves the digest unapplied, and the rerun retries it
# even though the files already match.
touch "$tmp/fail-restart"
: > "$tmp/tls/fullchain.pem"
echo "# retry" >> "$src/maddy.conf"
: > "$tmp/systemctl.log"
if reconcile 2>/dev/null; then check "failed restart fails the run" ok failed; else check "failed restart fails the run" failed failed; fi
check "failed restart leaves VERSION stale" "$([ "$(cat "$QA_MAIL_ROOT/VERSION" 2>/dev/null)" = "$(qa_mail_digest "$src")" ] && echo applied || echo stale)" stale
rm -f "$tmp/fail-restart"
: > "$tmp/systemctl.log"
reconcile
check "rerun retries the owed restart" "$(restarts)" 1
check "rerun then records the digest" "$(cat "$QA_MAIL_ROOT/VERSION")" "$(qa_mail_digest "$src")"

[ "$fail" = 0 ] || exit 1
echo "reconcile_test: ok"
