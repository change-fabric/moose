#!/usr/bin/env bash
# Reject a Terraform plan that destroys or replaces anything, or that sets a
# live switch to a value differing from today's yaml behavior
# (moose-email.yaml send.live true, moose-calendar.yaml invite.live false).
# Input: `terraform show -json <plan>` output. Uses host jq, else a container.
set -euo pipefail
plan="${1:?usage: tfplan-guard.sh plan.json}"
JQ_IMAGE="${MOOSE_JQ_IMAGE:-ghcr.io/jqlang/jq:1.7.1@sha256:096b83865ad59b5b02841f103f83f45c51318394331bf1995e187ea3be937432}"

filter='
  [ (.resource_changes // [])[]
    | select(.change.actions | index("delete"))
    | "\(.address): \(.change.actions | join("+"))" ] as $destroys
  | [ (.resource_changes // [])[]
    | select(.type == "aws_lambda_function")
    | select(.change.actions | (index("update") or index("create")))
    | . as $r
    | ($r.change.after.environment[0].variables // {}) as $v
    | ( if ($v | has("MOOSE_EMAIL_SEND_LIVE")) and $v.MOOSE_EMAIL_SEND_LIVE != "true"
        then "\($r.address): MOOSE_EMAIL_SEND_LIVE=\($v.MOOSE_EMAIL_SEND_LIVE) (yaml is true)" else empty end ),
      ( if ($v | has("MOOSE_CALENDAR_INVITE_LIVE")) and $v.MOOSE_CALENDAR_INVITE_LIVE != "false"
        then "\($r.address): MOOSE_CALENDAR_INVITE_LIVE=\($v.MOOSE_CALENDAR_INVITE_LIVE) (yaml is false)" else empty end )
  ] as $live
  | ($destroys | map("destroy/replace " + .)) + ($live | map("live switch " + .))
  | .[]'

if command -v jq >/dev/null 2>&1; then
  out=$(jq -r "$filter" "$plan")
else
  out=$(docker run --rm -i "$JQ_IMAGE" -r "$filter" <"$plan")
fi

if [[ -n "$out" ]]; then
  echo "tfplan-guard: REJECTED" >&2
  echo "$out" >&2
  exit 1
fi
echo "tfplan-guard: ok (no destroy, replace, or differing live switch)"
