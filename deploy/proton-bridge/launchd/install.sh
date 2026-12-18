#!/usr/bin/env bash
# Render and load the Proton Mail Bridge launch agent. Idempotent.
# MOOSE_BRIDGE_LABEL (required) names the agent; MOOSE_BRIDGE_BIN overrides the
# Bridge binary; MOOSE_BRIDGE_AGENT_DIR overrides ~/Library/LaunchAgents;
# MOOSE_BRIDGE_NO_LOAD=1 renders only (used by the test).
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
label="${MOOSE_BRIDGE_LABEL:-}"
if [ -z "$label" ]; then
  echo "set MOOSE_BRIDGE_LABEL (for example com.yourorg.proton-bridge)" >&2
  exit 2
fi
case "$label" in
  *[!A-Za-z0-9._-]*) echo "MOOSE_BRIDGE_LABEL has characters outside A-Za-z0-9._-" >&2; exit 2 ;;
esac
bin="${MOOSE_BRIDGE_BIN:-/Applications/Proton Mail Bridge.app/Contents/MacOS/bridge}"
dir="${MOOSE_BRIDGE_AGENT_DIR:-$HOME/Library/LaunchAgents}"
out="$dir/$label.plist"

mkdir -p "$dir"
xml_bin="$(printf '%s' "$bin" | sed -e 's/&/\&amp;/g' -e 's/</\&lt;/g' -e 's/>/\&gt;/g')"
esc_bin="$(printf '%s' "$xml_bin" | sed 's/[&|\\]/\\&/g')"
sed -e "s|@LABEL@|$label|g" -e "s|@BRIDGE_BIN@|$esc_bin|g" \
  "$here/com.example.proton-bridge.plist.tmpl" >"$out.tmp"
mv "$out.tmp" "$out"
echo "rendered $out"

if [ -f "$dir/Proton Mail Bridge.plist" ]; then
  echo "WARNING: Bridge's own autostart plist is present: $dir/Proton Mail Bridge.plist" >&2
  echo "Two launchers can race. Turn off Bridge's autostart (Bridge Settings, Advanced," >&2
  echo "Automatically start Bridge) and remove that plist." >&2
fi

if [ "${MOOSE_BRIDGE_NO_LOAD:-}" = "1" ]; then
  exit 0
fi

domain="gui/$(id -u)"
launchctl bootout "$domain/$label" 2>/dev/null || true
launchctl bootstrap "$domain" "$out"
launchctl print "$domain/$label" | grep -E 'state =|pid =|last exit' || true
