#!/usr/bin/env bash
# Fixture test for scripts/qa-inbox pending: no network, no AWS.
set -euo pipefail
cd "$(dirname "$0")/.."
# An empty home, so a private ~/.claude/cf/inbox.d override never leaks in.
QA_INBOX_HOME=$(mktemp -d)
export QA_INBOX_HOME
trap 'rm -rf "$QA_INBOX_HOME"' EXIT
export MOOSE_INBOX_PARTY=owner MOOSE_QA_PEER=partner
out=$(ruby scripts/qa-inbox --fixture scripts/testdata/qa-inbox/mixed.json)
expect='{"pending":3}
{"key":"[pr #147]","subject":"[pr #147] Open Gmail attachments by part id","created":"t2","cursor":"c2"}
{"key":"[question] Disconnect: hide or keep?","subject":"[resend] [question] Disconnect: hide or keep?","created":"t5","cursor":"c5"}
{"key":"[question] Which region for QA?","subject":"[question] Which region for QA?","created":"t10","cursor":"c10"}'
if [ "$out" != "$expect" ]; then
  echo "qa-inbox pending: unexpected output" >&2
  diff <(echo "$expect") <(echo "$out") >&2 || true
  exit 1
fi
echo "qa-inbox pending: ok (acked, status, unkeyed and other-party posts skipped; resend matches its original; acks case-insensitive; two questions stay distinct; acks from other parties ignored)"

# ack posts "ack <key>" with the note to the peer's role as the owner party.
record=$(mktemp)
QA_INBOX_CLIENT=scripts/testdata/qa-inbox/stub-client.rb QA_INBOX_RECORD="$record" CF_INBOX_SECRET=test-only \
  ruby scripts/qa-inbox ack '[issue #133]' --note 'merged in #147' >/dev/null
got=$(cat "$record"); rm -f "$record"
want='{"method":"POST","path":"messages/PARTNER","body":{"subject":"ack [issue #133]","body":"merged in #147"},"party":"owner"}'
if [ "$got" != "$want" ]; then
  echo "qa-inbox ack: unexpected request: $got" >&2
  exit 1
fi
# ack refuses a key without brackets.
if QA_INBOX_CLIENT=scripts/testdata/qa-inbox/stub-client.rb QA_INBOX_RECORD=/dev/null CF_INBOX_SECRET=test-only \
  ruby scripts/qa-inbox ack 'issue 133' 2>/dev/null; then
  echo "qa-inbox ack: accepted an unbracketed key" >&2
  exit 1
fi
echo "qa-inbox ack: ok (posts ack [key] with note to the peer's role as the owner; rejects unbracketed keys)"

# no defaults: without either party the script refuses, so no one is named in the repo.
for var in MOOSE_QA_PEER MOOSE_INBOX_PARTY; do
  if env -u "$var" ruby scripts/qa-inbox --fixture scripts/testdata/qa-inbox/mixed.json 2>/dev/null; then
    echo "qa-inbox: ran without $var" >&2
    exit 1
  fi
done
echo "qa-inbox parties: ok (refuses without MOOSE_INBOX_PARTY or MOOSE_QA_PEER)"

# Several peers: each post is checked against acks on its own sender's role,
# so an ack on the wrong peer's role does not count.
stub=scripts/testdata/qa-inbox/stub-client.rb two=scripts/testdata/qa-inbox/two-peers.json
out=$(MOOSE_QA_PEER=alpha,beta ruby scripts/qa-inbox --fixture "$two")
expect='{"pending":4}
{"key":"[issue #10]","subject":"[issue #10] alpha first","created":"t1","cursor":"c1","from":"alpha"}
{"key":"[issue #20]","subject":"[issue #20] beta first","created":"t2","cursor":"c2","from":"beta"}
{"key":"[question] alpha asks?","subject":"[question] alpha asks?","created":"t3","cursor":"c3","from":"alpha"}
{"key":"[issue #21]","subject":"[issue #21] beta second","created":"t4","cursor":"c4","from":"beta"}'
if [ "$out" != "$expect" ]; then
  echo "qa-inbox two peers: unexpected output" >&2
  diff <(echo "$expect") <(echo "$out") >&2 || true
  exit 1
fi
# Live pending path over the stub matches the fixture path.
live=$(MOOSE_QA_PEER=alpha,beta QA_INBOX_CLIENT=$stub QA_INBOX_MESSAGES=$two CF_INBOX_SECRET=test-only ruby scripts/qa-inbox pending)
[ "$live" = "$expect" ] || { echo "qa-inbox two peers: live pending differs" >&2; exit 1; }
echo "qa-inbox two peers: ok (interleaved posts; acks counted only on the sender's role; unlisted peer skipped)"

# Each ack goes to the role of whoever posted the key.
for case in '[issue #10]:ALPHA' '[issue #20]:BETA' '[ISSUE #21]:BETA' '[question] alpha asks?:ALPHA'; do
  key=${case%:*} role=${case##*:} record=$(mktemp)
  MOOSE_QA_PEER=alpha,beta QA_INBOX_CLIENT=$stub QA_INBOX_MESSAGES=$two QA_INBOX_RECORD="$record" CF_INBOX_SECRET=test-only \
    ruby scripts/qa-inbox ack "$key" >/dev/null
  path=$(ruby -rjson -e 'puts JSON.parse(File.read(ARGV[0]))["path"]' "$record"); rm -f "$record"
  [ "$path" = "messages/$role" ] || { echo "qa-inbox ack $key: went to $path, want messages/$role" >&2; exit 1; }
done
# --peer overrides; an unknown key with no --peer is refused.
record=$(mktemp)
MOOSE_QA_PEER=alpha,beta QA_INBOX_CLIENT=$stub QA_INBOX_MESSAGES=$two QA_INBOX_RECORD="$record" CF_INBOX_SECRET=test-only \
  ruby scripts/qa-inbox ack '[issue #10]' --peer beta >/dev/null
grep -q '"path":"messages/BETA"' "$record" || { echo "qa-inbox ack --peer: ignored" >&2; exit 1; }
rm -f "$record"
if MOOSE_QA_PEER=alpha,beta QA_INBOX_CLIENT=$stub QA_INBOX_MESSAGES=$two QA_INBOX_RECORD=/dev/null CF_INBOX_SECRET=test-only \
  ruby scripts/qa-inbox ack '[issue #404]' 2>/dev/null; then
  echo "qa-inbox ack: guessed a peer for an unknown key" >&2
  exit 1
fi
echo "qa-inbox ack routing: ok (ack goes to the sender's role; --peer overrides; unknown key refused)"

# Config layers: private file supplies me and peers; the environment wins over it.
mkdir -p "$QA_INBOX_HOME/.claude/cf/inbox.d"
project=$(basename "$(git remote get-url origin 2>/dev/null || pwd)" .git)
printf 'me: owner\npeers: [alpha, beta]\n' >"$QA_INBOX_HOME/.claude/cf/inbox.d/$project.yml"
out=$(env -u MOOSE_INBOX_PARTY -u MOOSE_QA_PEER ruby scripts/qa-inbox --fixture "$two" | head -1)
[ "$out" = '{"pending":4}' ] || { echo "qa-inbox config: private file not read: $out" >&2; exit 1; }
out=$(MOOSE_QA_PEER=beta ruby scripts/qa-inbox --fixture "$two")
expect='{"pending":2}
{"key":"[issue #20]","subject":"[issue #20] beta first","created":"t2","cursor":"c2"}
{"key":"[issue #21]","subject":"[issue #21] beta second","created":"t4","cursor":"c4"}'
[ "$out" = "$expect" ] || { echo "qa-inbox config: env did not override the file: $out" >&2; exit 1; }
rm -rf "$QA_INBOX_HOME/.claude"
echo "qa-inbox config: ok (private file read; MOOSE_* env overrides it; single peer output has no from)"

# Two peers post the same key: plain ack refuses and names both; --peer alpha
# acks alpha; once alpha's ack is on its role, plain ack routes to beta.
same=$(mktemp)
printf '%s' '{"OWNER":[{"from":"alpha","subject":"[issue #10] a","created":"t1","cursor":"c1"},{"from":"beta","subject":"[issue #10] b","created":"t2","cursor":"c2"}],"ALPHA":[],"BETA":[]}' >"$same"
run_ack() { MOOSE_QA_PEER=alpha,beta QA_INBOX_CLIENT=$stub QA_INBOX_MESSAGES=$same QA_INBOX_RECORD="$record" CF_INBOX_SECRET=test-only \
  ruby scripts/qa-inbox ack '[issue #10]' "$@"; }
out=$(MOOSE_QA_PEER=alpha,beta ruby scripts/qa-inbox --fixture "$same" | head -1)
[ "$out" = '{"pending":2}' ] || { echo "qa-inbox same key: want one row per peer, got $out" >&2; exit 1; }
record=$(mktemp)
if err=$(run_ack 2>&1 >/dev/null); then echo "qa-inbox same key: plain ack did not refuse" >&2; exit 1; fi
case "$err" in *alpha*beta*) ;; *) echo "qa-inbox same key: refusal does not name both: $err" >&2; exit 1 ;; esac
run_ack --peer alpha >/dev/null
grep -q '"path":"messages/ALPHA"' "$record" || { echo "qa-inbox same key: --peer alpha missed" >&2; exit 1; }
printf '%s' '{"OWNER":[{"from":"alpha","subject":"[issue #10] a","created":"t1","cursor":"c1"},{"from":"beta","subject":"[issue #10] b","created":"t2","cursor":"c2"}],"ALPHA":[{"from":"owner","subject":"ack [issue #10]","created":"t3","cursor":"c3"}],"BETA":[]}' >"$same"
run_ack >/dev/null
grep -q '"path":"messages/BETA"' "$record" || { echo "qa-inbox same key: second ack did not route to beta" >&2; exit 1; }
rm -f "$record" "$same"
echo "qa-inbox same key: ok (ambiguous ack refused naming both; --peer picks; then routes to the still-unacked peer)"
