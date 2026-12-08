# Agent inbox dry run

For a Claude Code session on a second machine, run by Patrick before Conner
gets access. It signs in as party `dryrun`, which has its own secret
(`moose/agent-inbox/secret/dryrun`) and can be revoked on its own.

## 1. Install or upgrade Change Fabric

```
brew tap change-fabric/cf
brew update && brew upgrade change-fabric || brew install change-fabric
change-fabric-install
```

Open a new Claude Code session afterwards so the hooks load.

## 2. Get the client

```
git clone https://github.com/change-fabric/moose.git && cd moose
git checkout agent-inbox   # until the PR merges
```

Work from this directory: the client reads `.env` in the current directory.

## 3. Stage the secret

Patrick copies `moose/agent-inbox/secret/dryrun` from Secrets Manager into
1Password. On the second machine, the agent runs (in the background):

```
ruby ~/.claude/cf/bin/secret_intake.rb intake --name CF_INBOX_SECRET --profile <your-aws-profile>
```

It writes a local HTML redirect file. Open it, paste the secret from
1Password into the upload page (hosted in your own AWS account), and submit.
Then:

```
ruby ~/.claude/cf/bin/secret_intake.rb push CF_INBOX_SECRET --to env:.env
```

Add the two non-secret lines to `.env` yourself (the agent cannot edit it):

```
CF_INBOX_URL=https://ocpmyde3yfuq6ket6dqkorrjte0jdbyn.lambda-url.us-east-1.on.aws/
CF_INBOX_PARTY=dryrun
```

## 4. Check it

```
scripts/cf-inbox-remote whoami                 # {"party":"dryrun"}
scripts/cf-inbox-remote version-check          # status ok, or prints the upgrade command
scripts/cf-inbox-remote doc get moose-qa-handoff --out moose-qa-handoff.md
echo "hello from the dry-run machine" | scripts/cf-inbox-remote send PATRICK --subject "dryrun hello"
```

## 5. Confirm receipt

In Patrick's first session (party `patrick`):

```
scripts/cf-inbox-remote poll PATRICK
```

The hello shows up with `"from":"dryrun"`. Reply with
`send DRYRUN --subject ...`; the second machine reads it with `poll DRYRUN`.

## Revoke

```
aws --profile change-fabric secretsmanager delete-secret \
  --secret-id moose/agent-inbox/secret/dryrun --force-delete-without-recovery
aws --profile change-fabric lambda update-function-configuration \
  --function-name moose-agent-inbox --description "dryrun revoked"
```

Or remove `dryrun` from `var.parties` and apply. Running
`scripts/agent-inbox-rotate dryrun` instead invalidates the old secret but
keeps the party.
