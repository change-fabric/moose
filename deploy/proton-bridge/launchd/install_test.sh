#!/usr/bin/env bash
# Renders the template into a temp dir; no launchctl calls.
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
fail() { echo "FAIL: $*" >&2; exit 1; }

export MOOSE_BRIDGE_NO_LOAD=1 MOOSE_BRIDGE_AGENT_DIR="$tmp"

# Missing label is refused.
if MOOSE_BRIDGE_LABEL= bash "$here/install.sh" >/dev/null 2>&1; then fail "empty label accepted"; fi

MOOSE_BRIDGE_LABEL=org.example.bridge bash "$here/install.sh" >/dev/null
plist="$tmp/org.example.bridge.plist"
[ -f "$plist" ] || fail "plist not rendered"
grep -q '<string>org.example.bridge</string>' "$plist" || fail "label not substituted"
grep -q '@' "$plist" && fail "placeholder left in output"
grep -q -- '--noninteractive' "$plist" || fail "missing --noninteractive"
grep -q '/tmp/proton-bridge.out.log' "$plist" || fail "missing stdout log"
grep -q '/tmp/proton-bridge.err.log' "$plist" || fail "missing stderr log"
if command -v plutil >/dev/null 2>&1; then
  plutil -lint "$plist" >/dev/null || fail "plutil lint"
else
  echo "plutil missing, lint skipped"
fi

# Idempotent: second run yields identical bytes.
cp "$plist" "$tmp/first"
MOOSE_BRIDGE_LABEL=org.example.bridge bash "$here/install.sh" >/dev/null
cmp -s "$plist" "$tmp/first" || fail "not idempotent"

# A binary path with XML-special characters still renders a valid plist.
MOOSE_BRIDGE_BIN='/Volumes/Tools & Apps <x>/bridge' MOOSE_BRIDGE_LABEL=org.example.amp bash "$here/install.sh" >/dev/null
amp="$tmp/org.example.amp.plist"
grep -q '/Volumes/Tools &amp; Apps &lt;x&gt;/bridge' "$amp" || fail "binary path not XML-escaped"
if command -v plutil >/dev/null 2>&1; then
  plutil -lint "$amp" >/dev/null || fail "plutil lint on escaped path"
fi

# Warns on Bridge's own autostart plist.
touch "$tmp/Proton Mail Bridge.plist"
warn="$(MOOSE_BRIDGE_LABEL=org.example.bridge bash "$here/install.sh" 2>&1 >/dev/null)"
case "$warn" in *autostart*) ;; *) fail "no autostart warning" ;; esac

echo "install_test: ok"
