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
