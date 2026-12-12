#!/usr/bin/env bash
# Heartbeat lifecycle with the SSM touch stubbed to append to a log. Runs in an
# alpine container (make qa-mail-host-test): the owner dies by SIGTERM, by
# SIGKILL (the heartbeat is orphaned), and the heartbeat also stops at
# --max-hours with a live owner (hours scaled by QA_MAIL_HOUR_SECONDS).
set -euo pipefail
cd "$(dirname "$0")/.."
qm="$PWD/scripts/qa-mail"
tmp="$(mktemp -d)"
trap 'kill $(jobs -p) 2>/dev/null || true; rm -rf "$tmp"' EXIT
export QA_MAIL_RUN_DIR="$tmp/run" QA_MAIL_INTERVAL=1 QA_MAIL_HOUR_SECONDS=3
export QA_MAIL_TOUCH_CMD="$tmp/touch"
printf '#!/bin/sh\necho touch >> %s/log\n' "$tmp" > "$tmp/touch"
chmod +x "$tmp/touch"
count() { wc -l < "$tmp/log" 2>/dev/null | tr -d ' ' || echo 0; }
fail=0
check() { if [[ "$2" == "$3" ]]; then echo "ok   $1"; else echo "FAIL $1: want '$3' got '$2'" >&2; fail=1; fi; }

# Owner shell starts the heartbeat in the background, like qa-run does.
owner_case() {
  local name="$1" sig="$2"
  : > "$tmp/log"; rm -f "$QA_MAIL_RUN_DIR/heartbeat.pid"
  bash -c '"$0" heartbeat --owner-pid $$ --max-hours 4 & wait' "$qm" &
  local owner=$!
  for _ in 1 2 3 4 5 6 7 8 9 10; do [[ -s "$QA_MAIL_RUN_DIR/heartbeat.pid" && "$(count)" -ge 1 ]] && break; sleep 0.5; done
  local hb; hb="$(cat "$QA_MAIL_RUN_DIR/heartbeat.pid")"
  check "$name: heartbeat touches while the owner lives" "$([[ "$(count)" -ge 1 ]] && echo yes)" yes
  kill "-$sig" "$owner"; wait "$owner" 2>/dev/null || true
  sleep 3   # one interval plus the loop's slack
  local n1; n1="$(count)"
  sleep 3
  check "$name: no touch after one interval" "$(count)" "$n1"
  check "$name: heartbeat process is gone" "$(kill -0 "$hb" 2>/dev/null && echo alive || echo gone)" gone
}
owner_case "SIGTERM" TERM
owner_case "SIGKILL" KILL

# Owner that is not the heartbeat's parent: kill -0 notices it is gone.
: > "$tmp/log"
sleep 300 & owner=$!
"$qm" heartbeat --owner-pid "$owner" --max-hours 4 & hb=$!
sleep 2
kill -KILL "$owner"; wait "$owner" 2>/dev/null || true
sleep 3
check "separate owner killed: heartbeat exits" "$(kill -0 "$hb" 2>/dev/null && echo alive || echo gone)" gone
wait "$hb" 2>/dev/null || true

# Max lifetime with a live owner: 1 hour is 3 seconds here.
: > "$tmp/log"
sleep 300 & owner=$!
"$qm" heartbeat --owner-pid "$owner" --max-hours 1 & hb=$!
sleep 6
check "max-hours: heartbeat exits with the owner alive" "$(kill -0 "$hb" 2>/dev/null && echo alive || echo gone)" gone
check "max-hours: it touched while it ran" "$([[ "$(count)" -ge 1 ]] && echo yes)" yes
check "max-hours: owner untouched" "$(kill -0 "$owner" 2>/dev/null && echo alive || echo gone)" alive
kill "$owner" 2>/dev/null || true; wait "$hb" 2>/dev/null || true

[[ "$fail" == 0 ]] || exit 1
echo "qa-mail_heartbeat_test: ok"
