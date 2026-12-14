# Remote CI

`scripts/remote-ci` runs one of moose's heavy suites on an on-demand AWS
CodeBuild machine instead of the Mac Mini, streams the log back, downloads the
results and prints the time and the estimated cost. GitHub-hosted CI stays as
it is; this is for agents and humans who want a full run before a push.

```sh
AWS_PROFILE=<profile> make remote-ci TARGET=pre-push
AWS_PROFILE=<profile> ./scripts/remote-ci run cover
AWS_PROFILE=<profile> ./scripts/remote-ci run e2e-web
AWS_PROFILE=<profile> ./scripts/remote-ci run e2e-web-shard --shards 2
AWS_PROFILE=<profile> ./scripts/remote-ci cost      # month-to-date spend
./scripts/remote-ci files                          # what would be uploaded
```

The exit status is the build's: 0 only when every build succeeded. Results
(`test/web/results`, `test/web/test-results`, `dist/cover*.out`,
`web/coverage`) land in `dist/remote-ci/<build-uuid>/`.

## What it is

`deploy/terraform/ci` (state key `moose/ci/terraform.tfstate`) creates:

- one private S3 bucket (SSE, public access blocked, TLS only): source zips
  under `src/` expire after 1 day, artifacts under `artifacts/` after 7;
- one CodeBuild project: Amazon Linux, privileged (the `scripts/` wrappers run
  docker), no VPC and so no NAT gateway, 30 minute build timeout, 5 minute
  queue timeout, at most 2 concurrent builds, local docker layer cache, logs
  in CloudWatch for 14 days;
- a build role that can write its logs, read `src/` and write `artifacts/`,
  and nothing else: no secrets and no AWS credentials worth anything reach a
  build;
- an invoker role (`<name>-invoker`) that `scripts/remote-ci` assumes, trusted
  only for `invoker_principal_arns`;
- the budget, its SNS topic and the stop action below.

Nothing runs between builds. There is no instance, runner or NAT to idle.

### What a build may run

The invoker sets only `REMOTE_CI_TARGET`, `REMOTE_CI_SHARD` and
`REMOTE_CI_COMMIT`. `deploy/ci/remote-ci-build` maps the target to a fixed
command and never evaluates the variables:

| Target | Command |
| --- | --- |
| `pre-push` | `make pre-push` (an upload whose Makefile lacks a target stops with a clear message) |
| `cover` | `make cover` |
| `e2e-web` | `make e2e-web` |
| `e2e-web-shard` | `make e2e-web E2E_SHARD=i/N` |

The invoker policy denies a StartBuild that overrides the buildspec, image,
environment type, compute type, privileged mode, service role, artifacts,
cache or logs, that points the source outside `src/`, or that sets any other
environment variable (each refusal checked live with a StartBuild as the
invoker). One override stays open: IAM has no condition key for
`timeoutInMinutesOverride`, so an invoker can raise one build's timeout to
CodeBuild's 8 hour maximum (about $7.20 on ARM large); the budget stop is the
backstop for that. The uploaded tree still carries its own Makefile, so the
build role, not the allow-list, is the security boundary.

### What the upload carries

Tracked files plus untracked files git does not ignore, never `.git`, `.env`
files (`*.example` excepted), `node_modules`, Terraform state, `*.tfvars`,
`backend.tf`, `tf.plan` or anything under a `secrets/` directory, no
symlink whose target is absolute or climbs with `..`, and no file over 50 MiB
(`REMOTE_CI_MAX_FILE_BYTES`; a bigger one stops the run). The merge-base zip
goes through the same deny list and carries no symlinks.
`scripts/remote-ci_test.sh` (run by `make test`) checks that list and the
target allow-list. A zip of the merge-base tree with `origin/main` rides
along; the build turns it and the upload into a two-commit git repo so
`make pre-push` and the coverage ratchet can diff against `origin/main`.

## Cost model

Rates are on-demand USD per build minute in us-east-1 from the AWS Price
List API (`offers/v1.0/aws/CodeBuild/current/us-east-1/index.json`, usage
types `USE1-Build-Min:ARM:g1.*` and `USE1-Build-Min:Linux:g1.*`, read
2026-12-14), kept in `local.price_per_minute` in `deploy/terraform/ci/main.tf`
and exposed as the `price_per_minute_usd` output that `scripts/remote-ci`
reads:

| Compute | vCPU / memory | USD per minute |
| --- | --- | --- |
| ARM medium | 4 / 8 GiB | 0.007 |
| ARM large (default) | 8 / 16 GiB | 0.015 |
| ARM xlarge | 32 / 64 GiB | 0.06 |
| x86 medium | 4 / 7 GB | 0.01 |
| x86 large | 8 / 15 GB | 0.02 |
| x86 xlarge | 36 / 72 GiB | 0.0798 |

Assumptions in the estimate: each build is billed from its start to its end
time, rounded up to a whole minute (queue and provisioning included, so the
estimate errs high); S3, CloudWatch Logs and data transfer are a few cents a
month at this volume and are left out. `remote-ci cost` shows the real
month-to-date number from Cost Explorer, which lags by up to a day.

## The $20 cap

`aws_budgets_budget` tracks ACTUAL cost tagged `Project=<project_tag>`
(default `moose-ci`; the provider's default tags put it on every resource,
and CodeBuild minutes are billed to the project's tags). Notices at 50, 80 and
100 percent go to the SNS topic and `budget_emails`. At 100 percent the
budget action (`APPLY_IAM_POLICY`, automatic approval) attaches
`<name>-budget-stop`, an explicit deny on `codebuild:StartBuild` and the
batch and retry calls, to the invoker role. From then on `remote-ci run`
fails at StartBuild.

Limits of the cap:

- Billing data reaches Budgets hours late, so spend can pass the cap by
  what runs in that window: at most 2 builds of 30 minutes at a time.
- The tag filter counts only once `Project` is an active cost allocation
  tag in the payer account.
- A build already running is not stopped; it ends by its 30 minute timeout
  (or a longer one an invoker set, see above).
- The deny stays until someone reverses it:
  `aws budgets execute-budget-action --account-id <id> --budget-name moose-remote-ci --action-id $(terraform output -raw budget_action_id) --execution-type REVERSE_BUDGET_ACTION`.

Check the wiring with
`aws budgets describe-budget-actions-for-budget --account-id <id> --budget-name moose-remote-ci`.

## Deploy

```sh
cd deploy/terraform/ci
cp backend.tf.example backend.tf            # fill in your state bucket and profile
cp env/ci.tfvars.example env/ci.tfvars      # profile, budget_emails, invoker_principal_arns
cd -
./scripts/terraform -chdir=deploy/terraform/ci init
./scripts/terraform -chdir=deploy/terraform/ci plan -var-file=env/ci.tfvars -out=tf.plan
./scripts/terraform -chdir=deploy/terraform/ci apply tf.plan
```

Set `compute_type` and `environment_type` to change the machine; the rate
output follows.

## Tear down

```sh
./scripts/terraform -chdir=deploy/terraform/ci destroy -var-file=env/ci.tfvars
```

The bucket is `force_destroy`, so its short-lived objects go with it.

## Measured runs

Smoke runs from the branch that added this, 2026-12-14, ARM large:

| Run | Wall clock (script) | Build time | Estimated cost |
| --- | --- | --- | --- |
| `remote-ci run pre-push` (Go steps and Terraform; no spec mapped) | 4m12s | 3m46s | $0.06 (4 min) |
| `remote-ci run pre-push` after rebasing on main's `make pre-push` (20 changed paths, same steps) | 4m33s | 3m56s | $0.06 (4 min) |
| `remote-ci run e2e-web-shard --shards 2` (all six projects, 452 tests) | 10m12s | 5m23s and 9m50s | $0.24 (6 + 10 min) |

All passed. The first pre-push run came from this branch merged with the
`make pre-push` branch before main had it; the second ran main's target.
Playwright splits
shards by test order, so shard 2 drew most of the WebKit projects and ran
almost twice as long. ARM large fits: a full e2e run costs about a quarter,
so the $20 cap covers about 80 of them a month. A larger machine would cost
more per minute than it saves, because the shards are serial browser work.
