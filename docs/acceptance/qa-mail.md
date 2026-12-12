# QA mail host acceptance run

Status: NOT RUN. No maintainer account has applied `qa_mail_enabled = true`
yet. What CI does prove, without AWS, is the plan shape in
`deploy/terraform/email/tests/qa_mail.tftest.hcl` (instance, IMDSv2, volume,
security group, role scope, alarms, nothing planned when disabled). The rows
below need a real account and stay `not run` until someone runs them. Nothing
here gates prod: prod keeps `qa_mail_enabled = false`.

Run in a fresh maintainer account with `env/qa.tfvars` (copy of
`env/qa.tfvars.example`): `plan -var-file=env/qa.tfvars -out=qa.plan`, then
apply. The host starts on first apply and runs the first-boot user data only.

| Step | Expected | Result |
| --- | --- | --- |
| 1. Plan with `env/prod.tfvars` | zero changes | not run |
| 2. Plan with `env/qa.tfvars` | no change to any `aws_lambda_function.*` `vpc_config` | not run |
| 3. After apply, `nmap -Pn -p 1-1024,993 qa-mail.<domain>` from a container | only 587 and 993 open | not run |
| 4. Resources in the account | no MX record, no Elastic IP, no NAT gateway | not run |
| 5. First boot, before any `qa-mail-start`: the qa-mail secret | has no value | not run |
| 6. First boot: `/var/lib/qa-mail/tls` | no certificate | not run |
| 7. First start (phase 9 `make qa-mail-start`) using only the instance role | passwords written to the secret, certificate issued by DNS-01, STARTTLS on 587 and TLS on 993 both verified | not run |
| 8. No maintainer credentials on the host | `aws sts get-caller-identity` on the host names the instance role | not run |
| 9. Idle stop | instance stops after 30 idle minutes; A record removed | not run |

Record one block per run: date, account (redacted), and the result of each step.

## Phase 9: host lifecycle (`make qa-mail-start`, `-stop`, `-status`)

Status: NOT RUN against AWS. No QA account was available. CI proves the pieces
that need no account (`make qa-mail-host-test`): the idle rule with a fake
clock, the reconcile digest behavior (unchanged does nothing, a `maddy.conf`
change restarts once, a rerun does not), and the heartbeat under SIGTERM,
SIGKILL and `--max-hours`. These rows need a QA account and stay `not run`.

| Step | Expected | Result |
| --- | --- | --- |
| 1. `make qa-mail-start` on a fresh host | credentials generated on the host into the secret, certificate issued, DNS matches the instance, verified TLS on 587 and 993, all before any login | not run |
| 2. Change a marker comment in `deploy/qa-mail/maddy.conf`, `make qa-mail-start` | `scripts/qa-mail status` shows the new digest; the maddy container restarted | not run |
| 3. `make qa-mail-start` again, no change | same digest; no restart | not run |
| 4. Kill `qa-run` with SIGTERM mid-run | touches stop; instance stops within 31 minutes; A record removed; public IP released | not run |
| 5. Same with SIGKILL | same | not run |
| 6. Restart after a stop | DNS points at the new IP; round trip passes | not run |
| 7. Unauthenticated connects to 587 in a loop for 35 minutes from a container | the instance still stops | not run |
