#!/bin/sh
# Stop the host when nothing has touched the activity timestamp for LIMIT
# minutes (default 30). Only `scripts/qa-mail touch` (SSM) resets it; inbound
# SMTP or IMAP traffic never does. poweroff plus
# instance_initiated_shutdown_behavior = "stop" stops the instance.
# Installed by reconcile.sh and run every minute by qa-mail-idle.timer.
# The env overrides exist for deploy/qa-mail/host/idle_test.sh.
set -eu
limit="${1:-30}"
f="${QA_MAIL_ACTIVITY_FILE:-/var/lib/qa-mail/last-activity}"
uptime_file="${QA_MAIL_UPTIME_FILE:-/proc/uptime}"
poweroff="${QA_MAIL_POWEROFF:-systemctl poweroff}"

[ -e "$f" ] || { touch "$f"; exit 0; }
# A host that only just booted carries the timestamp from before it stopped.
# start touches it once the host is configured, so give it the full limit first.
up=$(( $(cut -d. -f1 "$uptime_file") / 60 ))
[ "$up" -ge "$limit" ] || exit 0
age=$(( ( $(date +%s) - $(stat -c %Y "$f") ) / 60 ))
if [ "$age" -ge "$limit" ]; then
  # shellcheck disable=SC2086
  exec $poweroff
fi
