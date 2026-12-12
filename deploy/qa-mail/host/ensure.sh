#!/bin/bash
# Host half of `scripts/qa-mail start`, run over SSM after reconcile:
# credentials, certificate, service, mailboxes, activity stamp. Uses only the
# instance role. Secrets never reach stdout, argv or the SSM output.
#   ensure.sh SECRET_ARN HOSTNAME
set -euo pipefail
arn="$1"; host="$2"
tls=/var/lib/qa-mail/tls
umask 077

# Only "the secret has no value yet" means first boot. Any other read failure
# (throttling, a network blip, a permissions error) stops here instead of
# overwriting credentials that already exist.
err="$(mktemp)"
if existing="$(aws secretsmanager get-secret-value --secret-id "$arn" --query SecretString --output text 2>"$err")"; then
  rc=0
else
  rc=$?
fi
if [ "$rc" != 0 ]; then
  grep -q ResourceNotFoundException "$err" || { cat "$err" >&2; rm -f "$err"; echo "ensure: could not read the qa-mail secret" >&2; exit 1; }
  existing=""
fi
rm -f "$err"
if [ -z "$existing" ] || [ "$existing" = None ]; then
  tmp="$(mktemp)"
  trap 'rm -f "$tmp"' EXIT
  printf '{"alice":"%s","bob":"%s"}' "$(openssl rand -base64 32)" "$(openssl rand -base64 32)" > "$tmp"
  aws secretsmanager put-secret-value --secret-id "$arn" --secret-string "file://$tmp" >/dev/null
  existing="$(cat "$tmp")"
  echo "ensure: generated mailbox credentials into the qa-mail secret"
fi
QA_MAIL_ALICE_PASSWORD="$(printf '%s' "$existing" | python3 -c 'import json,sys; print(json.load(sys.stdin)["alice"])')"
QA_MAIL_BOB_PASSWORD="$(printf '%s' "$existing" | python3 -c 'import json,sys; print(json.load(sys.stdin)["bob"])')"
export QA_MAIL_ALICE_PASSWORD QA_MAIL_BOB_PASSWORD

before="$(sha256sum "$tls/fullchain.pem" 2>/dev/null || true)"
/usr/local/sbin/qa-mail-cert "$host"
if [ ! -e "$tls/fullchain.pem" ]; then
  install -m 0644 "/etc/letsencrypt/live/$host/fullchain.pem" "$tls/fullchain.pem"
  install -m 0600 "/etc/letsencrypt/live/$host/privkey.pem" "$tls/privkey.pem"
fi
after="$(sha256sum "$tls/fullchain.pem")"
if [ "$before" != "$after" ] && [ -n "$before" ]; then
  systemctl restart qa-mail.service
else
  systemctl start qa-mail.service
fi

cd /opt/qa-mail
MADDY_HOSTNAME="$host" QA_MAIL_TLS_DIR="$tls" ./seed.sh
touch /var/lib/qa-mail/last-activity
echo "ensure: credentials, certificate and mailboxes are in place"
