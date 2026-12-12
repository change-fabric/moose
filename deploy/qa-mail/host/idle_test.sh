#!/bin/sh
# Unit test for qa-mail-idle.sh with a fake clock: the timestamp's mtime is set
# with `touch -d`. Runs in an alpine container (make qa-mail-host-test).
set -eu
here="$(cd "$(dirname "$0")" && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
export QA_MAIL_ACTIVITY_FILE="$tmp/last-activity"
export QA_MAIL_UPTIME_FILE="$tmp/uptime"
cat > "$tmp/poweroff" <<SH
#!/bin/sh
echo poweroff >> "$tmp/log"
SH
chmod +x "$tmp/poweroff"
export QA_MAIL_POWEROFF="$tmp/poweroff"

fail=0
# run NAME UPTIME_MIN AGE_MIN EXPECT(poweroff|stay)
run() {
  name="$1"; up="$2"; age="$3"; want="$4"
  : > "$tmp/log"
  echo "$((up * 60)).00 0.00" > "$tmp/uptime"
  touch -d "@$(( $(date +%s) - age * 60 ))" "$QA_MAIL_ACTIVITY_FILE"
  sh "$here/qa-mail-idle.sh" 30
  got=stay; [ -s "$tmp/log" ] && got=poweroff
  if [ "$got" = "$want" ]; then echo "ok   $name"; else echo "FAIL $name: want $want got $got" >&2; fail=1; fi
}

touch "$QA_MAIL_ACTIVITY_FILE"
run "fresh timestamp stays up"            120 1   stay
run "29 minutes idle stays up"            120 29  stay
run "30 minutes idle powers off"          120 30  poweroff
run "31 minutes idle powers off"          120 31  poweroff
run "just booted with a stale stamp"      5   600 stay

# A missing timestamp is created and never powers off.
rm -f "$QA_MAIL_ACTIVITY_FILE"; : > "$tmp/log"
echo "7200.00 0.00" > "$tmp/uptime"
sh "$here/qa-mail-idle.sh" 30
if [ -e "$QA_MAIL_ACTIVITY_FILE" ] && [ ! -s "$tmp/log" ]; then echo "ok   missing timestamp is created"; else echo "FAIL missing timestamp" >&2; fail=1; fi

# Inbound traffic is not activity: nothing but touching the file resets it.
[ "$fail" = 0 ] || exit 1
echo "idle_test: ok"
