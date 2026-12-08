#!/bin/sh
# Runs inside the browserless Chromium image (see the a11y-web Makefile target):
# starts the local test stack, then runs axe-core over the workspace states for
# a Google-only deployment and one with email.microsoft.enabled.
set -eu
/webfixture -listen 127.0.0.1:8110 >/tmp/fixture.log 2>&1 &
pid=$!
trap 'kill "$pid" 2>/dev/null || true' EXIT
status=0
for providers in google google,microsoft; do
  echo "== axe, workspace states, providers $providers"
  MOOSE_AXE_PROVIDERS="$providers" node /axe-pages.mjs --spa http://localhost:8110 || status=1
done
[ "$status" -eq 0 ] || { echo "--- fixture log"; cat /tmp/fixture.log; }
exit "$status"
