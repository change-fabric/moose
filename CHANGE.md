---
# No change_config: moose has no cf:change lanes it can run yet, so every
# require_change_pass below is false and CI (ci.yml) is the gate.
change_policy:
  protected_branches: [main]
  promotion:
    main:
      review_required: false
      self_review_allowed: true
      require_change_pass: false
      ci_gate: "ci.yml: build, vet, test, store conformance, license, approver page axe, format, web build, drift, bundle size, npm license, web e2e (Chromium and WebKit, Google-only and microsoft.enabled), screenshot matrix, workspace axe"
      ci_skippable: false
  # Only a phone passkey approval with a console receipt stands for a step
  # approval, an override or an autopilot window. The pins are the enrolled
  # approval console's rpId and the sha256 of its receipt public key.
  require_approval_proof: passkey
  approval_pins:
    receipt_key_fingerprint: "sha256:ead61b9e816a6d105731b3fb9d8a62d1334312e321137be3b76bb5cdc32a3feb"
    rp_id: vai7tydo256udjsmjflaa5vvnq0kzgmj.lambda-url.us-east-1.on.aws
  admin_bypass:
    allowed: true
    require_change_pass: false
    # The merge bar from AGENTS.md, shown in the merge guard's note.
    conditions: >-
      Branch rebased clean on main; CI green at head, or a local run of the CI
      steps at head posted as a PR comment with sha and output when CI itself
      is broken; no unresolved P0 or P1 from cf:code-review or the Codex review
      bot; zero unresolved review threads; PR title and body roasted with no
      P0 or P1 left.
    # A PR touching these merges only at a phone-approved head.
    carve_out_paths:
      - CHANGE.md
      - AGENTS.md
      - PRINCIPLES.md
      - deploy/terraform/**
---

# CHANGE.md

The change-fabric policy for moose. Gates read the front matter above from
`main` (or the PR base), never the working tree, so a change here takes
effect only after it merges.
