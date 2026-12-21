# moose

Self-hostable data access for coding agents. Go services expose MCP servers,
a REST API and a CLI over live sources: `moose-drive` (Google Drive, on the
tailnet), `moose-email` and `moose-calendar` (Gmail, Google Calendar and,
behind a flag, Microsoft Graph), and `moose-approver` (passkey approvals for
anything irreversible). Content passes through on request; moose keeps no copy.

Read first:

1. `README.md`: surfaces, package map, Mac Mini and Drive deploys, releases.
2. `PRINCIPLES.md`: the rules this repo holds, each with its enforcer.
3. `docs/email-tenant.md`: the moose-email and calendar deploy runbook.
4. `docs/microsoft-graph-spike.md` and `docs/acceptance/`: the UNVERIFIED
   provider assumptions and the runs that gate the off-by-default flags.

## Must know

1. Go is never installed on the host. Run it only through `./scripts/go`,
   which uses the `golang` Docker image: `./scripts/go test ./...`, or
   `make docs-check build test vet` (the Makefile defaults `GO` to `./scripts/go`).
2. The production Terraform root is `deploy/terraform/email`. Build the zips
   first (`make lambda-email lambda-calendar lambda-approver lambda-sweeper`),
   then `plan -var-file=env/prod.tfvars -out=tf.plan` and `apply tf.plan`.
3. `email.send.live` is on in prod (`deploy/lambda/moose-email.yaml`): an
   approved send delivers real mail. Set it false for a dry run.
   `email.microsoft.enabled` and `email.calendar.invite.live` ship off; turning
   one on in the YAML is its own PR, after the matching acceptance run passes.
   One tenant turns Microsoft on with `microsoft_enabled = true` in its tfvars,
   with no YAML edit. `email.proton.enabled` is on in the YAML, and Terraform
   turns it off for a tenant without `proton_bridge_enabled`. To turn it off with
   the gateway in place, set that YAML key false and redeploy: existing requests
   stay, but approved Proton sends are blocked.
4. Squash merge. One concern per PR.

## Merge bar

An agent may merge (auto mode or admin bypass) only when all of these hold:

1. The branch is rebased clean on `main`.
2. CI is green at head. If CI itself is broken (for example Actions minutes
   are overrun), a local run of the CI steps at head, posted as a PR comment
   with the commit sha and the output, stands in.
3. No unresolved P0 or P1 finding from `cf:code-review` or the ChatGPT Codex
   review bot.
4. Zero unresolved review threads.
5. The PR title and body went through `cf:roast` with no P0 or P1 left.

Anything short of that waits for the owner.

## QA partner inbox

The QA partner's agent posts every issue, PR and finding to the moose agent
inbox (the owner's role) under the contract in the inbox doc
`moose-qa-handoff`, Step 0. `.cf/inbox.yml` holds the endpoint and AWS
profile and names nobody. Put your own party and your peers in
`~/.claude/cf/inbox.d/moose.yml` (`me: owner`, `peers: [alice, bob]`);
`MOOSE_INBOX_PARTY`, `MOOSE_QA_PEER` (comma separated) and
`MOOSE_INBOX_PROFILE` override it. The owner's side keeps its half:

1. At the start of any session that touches QA work, and before ending it,
   run `scripts/qa-inbox pending` (needs a party, at least one peer and a
   fresh AWS login). With several peers each row names its sender in `from`,
   and `ack` posts to that sender's role.
2. Act on each pending key: read the issue or PR, review and merge under the
   merge bar, or answer the question.
3. Ack each key once handled: `scripts/qa-inbox ack '[issue #N]' --note '...'`.
   Unacked keys come back as `[resend]` after 24 hours.
4. Slack carries nothing for agents. When the owner relays something from
   Slack, check that it is in the inbox too.
