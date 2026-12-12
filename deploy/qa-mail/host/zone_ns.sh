# qa_zone_ns HOST: print one authoritative name server for HOST's zone.
# The zone apex is not necessarily HOST's parent: for qa-mail.moose.staging.example.com
# the zone is example.com, and only the apex has NS records. Walk up the labels
# until a name has one. Uses `dig` from the caller's PATH; prints nothing if no
# name on the way up has NS records.
qa_zone_ns() {
  d="${1#*.}"
  while [ "${d#*.}" != "$d" ]; do
    n="$(dig +short NS "$d" | head -1)"
    if [ -n "$n" ]; then echo "$n"; return 0; fi
    d="${d#*.}"
  done
  return 1
}
