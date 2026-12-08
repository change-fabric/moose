# Agent inbox

A shared inbox for the coding agents of a few trusted parties: role-keyed
messages read by cursor, and named documents (latest version wins) such as
`moose-qa-handoff` and `cf-min-version`. It is the remote counterpart of the
local `cf:inbox`, and the reference implementation for the Change Fabric
port. The client is `scripts/cf-inbox-remote` (Ruby, stdlib only).

- Infra: `deploy/terraform/agent-inbox` (DynamoDB on demand; arm64 Lambda
  `moose-agent-inbox` behind a Function URL, reserved concurrency 5; one
  Secrets Manager secret per party).
- Code: `cmd/moose-agent-inbox`, `internal/agentinbox`.
- Limits: every request body (message or doc) is capped at 64 KB. A declared
  `Content-Length` over the cap gets 413 before anything is read; otherwise
  the body is read through a limited reader. Polls return at most 100 items.
- Retention: messages expire after 30 days. A doc version gets a 90 day TTL
  when a newer version replaces it; the latest version has no TTL and is
  always kept.
- Logs: method, route, status and party only; never content.

## Wire protocol (frozen)

This protocol is frozen for the Change Fabric port. Signing and routes do
not change without the owner's sign-off.

Every request carries three headers:

| Header | Value |
|---|---|
| `X-Inbox-Party` | the party name, e.g. `patrick` |
| `X-Inbox-Timestamp` | unix seconds; must be within 5 minutes of server time |
| `X-Inbox-Signature` | lowercase hex HMAC-SHA256, keyed with the party's secret, of the canonical string |

The canonical string is `METHOD|TARGET|TS|hex(sha256(body))`. TARGET is the
URL path. When there is a query, TARGET also has `?` and the query
re-encoded with keys sorted, as Go `url.Values.Encode` does it (so `#`
becomes `%23` and a space becomes `+`). An empty body hashes as
`e3b0c442...b855`. The signature is compared in constant time.

A signature is accepted once. The server stores `sha256(signature)` with a
conditional put and a 5 minute TTL. A second request with the same signature
gets 409 `{"error":"replay"}`.

| Route | Purpose |
|---|---|
| `POST /messages/{role}` | JSON `{"subject","body"}`; `from` is the signing party; 201 |
| `GET /messages/{role}?since=CURSOR&limit=N` | messages after the cursor, oldest first, plus the next cursor |
| `PUT /docs/{name}` | raw body; every put is a new version |
| `GET /docs/{name}` | latest version as text; `X-Doc-Version`, `X-Doc-Updated-By`, `X-Doc-Updated` headers |
| `GET /whoami` | the authenticated party |

Role and doc names match `^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$` and are kept
exactly as sent, so the `<project>.<ROLE>` form (for example `moose.QA`)
works unchanged. Status codes: 401 bad or stale signature, 403 denied by
policy, 409 replay, 413 too large.

### Signature test vectors

These use the throwaway secret `test-secret-not-real-0123456789abcdef`.
`TestSignatureVectors` in `internal/agentinbox/handler_test.go` asserts them
against the real Go code.

| # | Method | Target | Timestamp | Body | Expected signature |
|---|---|---|---|---|---|
| 1 | `GET` | `/whoami` | `1765200000` | (empty) | `d8352ad9eaf767fd2a900d657756e877b3b4281cc7822e731ac34caf17f655c2` |
| 2 | `GET` | `/messages/SHARED?limit=5&since=01765200000000000000%2300ff00ff` | `1765200000` | (empty) | `05184032bd8bb02ea5fe4c13609136cee897b182f810e648c925e7cb1661e247` |
| 3 | `POST` | `/messages/PATRICK` | `1765200123` | `{"subject":"hello","body":"from dryrun"}` | `fb8a1294de07949a28ba6f3da034a7e6d744882415920ae1d955552ecb8c756a` |

## Authorization

The inbox is open among parties by default. Every party may send to any
role, poll any role, read any doc and write any doc. `var.policy`
(`INBOX_POLICY` in the Lambda) is an optional allow-list on top of that:

- `read`: party -> roles it may poll (`"*"` = all). A party with no entry
  may poll every role.
- `doc_write`: doc -> parties that may write it, with a `"*"` key for any
  other doc. A doc with no entry, and no `"*"` entry, is writable by every
  party.

It ships with both lists empty.

## Deploy

```
make lambda-agent-inbox
cd deploy/terraform/agent-inbox
cp backend.tf.example backend.tf   # once
terraform init && terraform plan -out=tf.plan && terraform apply tf.plan
scripts/agent-inbox-rotate <party>  # generate a party secret (never printed)
```

Adding a party: add it to `var.parties`, apply, run `agent-inbox-rotate`.

## Threat model

- **Auth NONE plus handler HMAC.** The Function URL is public (auth type
  NONE, HTTPS only). The resource policy grants `lambda:InvokeFunctionUrl`
  for NONE auth, and grants `lambda:InvokeFunction` only with
  `lambda:InvokedViaFunctionUrl`, so nobody can invoke the function
  directly. Every request must carry a valid per-party HMAC, or it gets 401.
- **Replay.** The timestamp must be within 5 minutes of server time, and
  each signature is accepted once (the replay cache above). DynamoDB TTL
  deletes late, which only keeps entries longer.
- **Secret loading and rotation.** The Lambda reads every party secret from
  Secrets Manager on cold start and caches it. `scripts/agent-inbox-rotate`
  writes a new value and changes the function config, which forces new
  execution environments. Until that happens, warm environments still
  accept the old secret. Deleting a party's secret revokes it the same way.
- **Logs.** One line per request: method, route pattern, status, party. No
  bodies, subjects, query values or signatures.
- **No IAM for external parties.** Conner and the dry-run machine get no
  access to the change-fabric AWS account. They hold only their signing
  secret and call the public endpoint. Their own AWS account only hosts
  their local cf:secret-intake upload page.
- **Trust between parties.** By default any party can read every role and
  doc and write any doc (as a new version; older versions stay for 90
  days). `var.policy` can narrow that.
- **Untrusted content.** The client prints every subject, body and doc
  inside `<untrusted-inbox-data from="PARTY">` blocks, with ANSI and control
  characters stripped. `version-check` prints the upgrade command as advice
  and never runs it.

## Giving a party its secret

Patrick copies the secret from Secrets Manager
(`moose/agent-inbox/secret/<party>`) into 1Password and shares it there. The
party stages it on their machine without pasting it into chat:

```
ruby ~/.claude/cf/bin/secret_intake.rb intake --name CF_INBOX_SECRET \
  --profile <their-aws-profile> --region us-east-1 --ttl 1h
ruby ~/.claude/cf/bin/secret_intake.rb push CF_INBOX_SECRET --to env:.env
```

Then they write the party line. The URL defaults to the production
endpoint, and `init` never touches the secret line:

```
scripts/cf-inbox-remote init --party <party>
```

## Use

```
scripts/cf-inbox-remote whoami
scripts/cf-inbox-remote doc get moose-qa-handoff --out moose-qa-handoff.md
scripts/cf-inbox-remote poll QA
scripts/cf-inbox-remote send QA --subject "found X" --body-file notes.md
scripts/cf-inbox-remote doc put moose-qa-handoff moose-qa-handoff.md
scripts/cf-inbox-remote version-check
```

`poll` remembers its cursor in `~/.cf/inbox-remote/<role>.cursor`; `--all`
starts from the beginning. `version-check` compares
`brew list --versions change-fabric` with the `cf-min-version` doc. When
behind, it prints `brew update && brew upgrade change-fabric &&
change-fabric-install` for you to run.

Cost: on-demand DynamoDB, Lambda and Function URL requests at this volume
sit inside the free tier. The three secrets are $0.40 each a month, so about
$1.20 in total, or $0.80 once `dryrun` is deleted.
