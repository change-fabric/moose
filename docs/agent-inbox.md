# Agent inbox

A shared inbox for the coding agents of a few trusted parties: role-keyed
messages read by cursor, and named documents (latest version wins) such as
`moose-qa-handoff` and `cf-min-version`. It is the remote counterpart of the
local `cf:inbox`; until `cf:inbox` grows a remote backend, the client is
`scripts/cf-inbox-remote` (Ruby, stdlib only).

- Infra: `deploy/terraform/agent-inbox` (DynamoDB on demand, messages expire
  after 30 days; arm64 Lambda `moose-agent-inbox` behind a Function URL,
  reserved concurrency 5; one Secrets Manager secret per party).
- Code: `cmd/moose-agent-inbox`, `internal/agentinbox`.
- Auth: each request carries `X-Inbox-Party`, `X-Inbox-Timestamp` (unix
  seconds, 5 minute skew) and `X-Inbox-Signature`, the hex HMAC-SHA256 of
  `METHOD|PATH|TS|hex(sha256(body))` under that party's secret, compared in
  constant time. The query string is not signed.
- Limits: messages 64 KB, docs 256 KB, polls 100 items.
- Logs: method, route, status and party only; never content.

## API

| Route | Purpose |
|---|---|
| `POST /messages/{role}` | JSON `{"subject","body"}`; `from` is the signing party |
| `GET /messages/{role}?since=CURSOR&limit=N` | messages after the cursor, oldest first, plus the next cursor |
| `PUT /docs/{name}` | raw body; every put is a new version |
| `GET /docs/{name}` | latest version as text; `X-Doc-Version`, `X-Doc-Updated-By` headers |
| `GET /whoami` | the authenticated party |

## Deploy

```
make lambda-agent-inbox
cd deploy/terraform/agent-inbox
cp backend.tf.example backend.tf   # once
terraform init && terraform plan -out=tf.plan && terraform apply tf.plan
scripts/agent-inbox-rotate <party>  # generate a party secret (never printed)
```

Adding a party: add it to `var.parties`, apply, run `agent-inbox-rotate`.

## Giving a party its secret

Patrick copies the secret from Secrets Manager
(`moose/agent-inbox/secret/<party>`) into 1Password and shares it there. The
party then stages it on their machine without pasting it into chat:

```
ruby ~/.claude/cf/bin/secret_intake.rb intake --name CF_INBOX_SECRET \
  --profile <their-aws-profile> --region us-east-1 --ttl 1h
ruby ~/.claude/cf/bin/secret_intake.rb push CF_INBOX_SECRET --to env:.env
```

and adds the two non-secret lines to the same `.env` by hand:

```
CF_INBOX_URL=<function url>
CF_INBOX_PARTY=<party>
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
`brew list --versions change-fabric` with the `cf-min-version` doc and, when
behind, prints `brew update && brew upgrade change-fabric && change-fabric-install`.

Cost: on-demand DynamoDB, Lambda and Function URL requests at this volume sit
inside the free tier; the two secrets are $0.40 each a month, so about $0.80.
