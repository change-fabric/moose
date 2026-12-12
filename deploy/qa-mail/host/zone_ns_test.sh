#!/bin/sh
# Unit test for zone_ns.sh with a fake dig. Runs in an alpine container
# (make qa-mail-host-test).
set -eu
here="$(cd "$(dirname "$0")" && pwd)"
dig() {
  # dig +short NS NAME: only the zone apexes below have name servers
  case "$3" in
    example.com) echo ns-1.zone.test ;;
    acme.co.uk) echo ns-2.zone.test ;;
  esac
}
. "$here/zone_ns.sh"
fail=0
check() {
  host="$1"; want="$2"
  got="$(qa_zone_ns "$host" || true)"
  if [ "$got" != "$want" ]; then echo "zone_ns: $host -> '$got', want '$want'" >&2; fail=1; fi
}
check qa-mail.example.com ns-1.zone.test
check qa-mail.moose.example.com ns-1.zone.test
check qa-mail.moose.staging.example.com ns-1.zone.test
check mailtest.acme.co.uk ns-2.zone.test
check qa-mail.unknown.test ""
check localhost ""
[ "$fail" = 0 ] && echo "zone_ns: ok (apex found for 1, 2 and 3 labels above it; none when no name has NS)"
exit "$fail"
