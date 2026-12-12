#!/bin/sh
# Idempotent host sync, run over SSM by `scripts/qa-mail reconcile`.
#   reconcile.sh DIGEST SRC_DIR
# SRC_DIR is the unpacked deploy/qa-mail tree the laptop sent. If /opt/qa-mail
# already carries DIGEST nothing happens. Otherwise the tree replaces
# /opt/qa-mail, the host scripts are installed, and the mail service restarts
# only when compose.yaml or maddy.conf changed (and a certificate exists).
# The path overrides exist for deploy/qa-mail/host/reconcile_test.sh.
set -eu
want="$1"; src="$2"
root="${QA_MAIL_ROOT:-/opt/qa-mail}"
sbin="${QA_MAIL_SBIN:-/usr/local/sbin}"
dropin="${QA_MAIL_DROPIN:-/etc/systemd/system/qa-mail-idle.timer.d}"
tls="${QA_MAIL_TLS:-/var/lib/qa-mail/tls}"

# shellcheck disable=SC1091
. "$src/host/digest.sh"
got="$(qa_mail_digest "$src")"
if [ "$got" != "$want" ]; then
  echo "reconcile: tree digest $got does not match the digest sent $want" >&2
  exit 1
fi
if [ "$(cat "$root/VERSION" 2>/dev/null || true)" = "$want" ]; then
  echo "reconcile: unchanged $want"
  exit 0
fi

new="$root.new"
rm -rf "$new" "$root.old"
mkdir -p "$new"
cp -a "$src/." "$new/"
printf '%s\n' "$want" > "$new/VERSION"
chmod 0755 "$new/seed.sh" "$new"/host/*.sh

restart=0
for f in compose.yaml maddy.conf; do
  cmp -s "$root/$f" "$new/$f" 2>/dev/null || restart=1
done

# Swap: two renames, the old tree stays on disk until the new one is in place.
if [ -d "$root" ]; then mv "$root" "$root.old"; fi
mv "$new" "$root"
rm -rf "$root.old"

install -d "$sbin" "$dropin"
install -m 0755 "$root/host/qa-mail-idle.sh" "$sbin/qa-mail-idle"
timer_changed=0
cmp -s "$root/host/qa-mail-idle-1min.conf" "$dropin/1min.conf" 2>/dev/null || timer_changed=1
install -m 0644 "$root/host/qa-mail-idle-1min.conf" "$dropin/1min.conf"
systemctl daemon-reload
[ "$timer_changed" = 0 ] || systemctl restart qa-mail-idle.timer

if [ "$restart" = 1 ] && [ -e "$tls/fullchain.pem" ]; then
  systemctl restart qa-mail.service
  echo "reconcile: applied $want and restarted qa-mail"
else
  echo "reconcile: applied $want (no restart)"
fi
