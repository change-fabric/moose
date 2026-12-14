# Plan-level checks (targeted at the QA mail resources, since the rest of the
# root has plan-time unknowns the mock cannot fill) for the QA mail host. No AWS calls: the provider is mocked.
mock_provider "aws" {
  mock_data "aws_ssm_parameter" {
    defaults = { value = "ami-00000000000000000" }
  }
  mock_data "aws_vpc" {
    defaults = { id = "vpc-00000000" }
  }
  mock_data "aws_subnets" {
    defaults = { ids = ["subnet-00000000"] }
  }
  mock_data "aws_ec2_instance_type_offerings" {
    defaults = { locations = ["us-east-1a"] }
  }
  mock_data "aws_iam_policy_document" {
    defaults = { json = "{\"Version\":\"2012-10-17\",\"Statement\":[]}" }
  }
  mock_data "aws_caller_identity" {
    defaults = { account_id = "123456789012" }
  }
}

# The secret ARN is computed; the role policy embeds it, so pin it at plan time.
override_resource {
  target          = aws_secretsmanager_secret.qa_mail
  override_during = plan
  values = {
    arn = "arn:aws:secretsmanager:us-east-1:123456789012:secret:moose-email-qa/qa-mail-AbCdEf"
  }
}

variables {
  aws_profile          = "test"
  env                  = "qa"
  domain_name          = "qa.example.org"
  route53_zone_id      = "ZTEST"
  owner                = "test"
  github_repository_id = "1"
  budget_emails        = ["a@example.org"]
}

run "disabled_creates_nothing" {
  command = plan
  variables { qa_mail_enabled = false }
  plan_options {
    target = [
      aws_instance.qa_mail,
      aws_iam_role_policy.qa_mail,
      aws_iam_role_policy_attachment.qa_mail_ssm,
      aws_cloudwatch_metric_alarm.qa_mail_status,
      aws_cloudwatch_metric_alarm.qa_mail_runtime,
      aws_secretsmanager_secret.qa_mail,
    ]
  }

  assert {
    condition     = length(aws_instance.qa_mail) == 0 && length(aws_security_group.qa_mail) == 0 && length(aws_iam_role.qa_mail) == 0 && length(aws_secretsmanager_secret.qa_mail) == 0 && length(aws_cloudwatch_metric_alarm.qa_mail_status) == 0 && length(aws_cloudwatch_metric_alarm.qa_mail_runtime) == 0
    error_message = "qa_mail_enabled=false must plan no QA mail resource"
  }
}

run "enabled_instance_shape" {
  command = plan
  variables { qa_mail_enabled = true }
  plan_options {
    target = [
      aws_instance.qa_mail,
      aws_iam_role_policy.qa_mail,
      aws_iam_role_policy_attachment.qa_mail_ssm,
      aws_cloudwatch_metric_alarm.qa_mail_status,
      aws_cloudwatch_metric_alarm.qa_mail_runtime,
      aws_secretsmanager_secret.qa_mail,
    ]
  }

  assert {
    condition     = aws_instance.qa_mail[0].instance_type == "t4g.micro" && aws_instance.qa_mail[0].associate_public_ip_address == true && aws_instance.qa_mail[0].instance_initiated_shutdown_behavior == "stop"
    error_message = "t4g.micro, auto public IP, shutdown behavior stop"
  }
  assert {
    condition     = aws_instance.qa_mail[0].metadata_options[0].http_tokens == "required" && aws_instance.qa_mail[0].metadata_options[0].http_put_response_hop_limit == 1
    error_message = "IMDSv2 required with hop limit 1"
  }
  assert {
    condition     = aws_instance.qa_mail[0].root_block_device[0].encrypted == true && aws_instance.qa_mail[0].root_block_device[0].volume_size == 8 && aws_instance.qa_mail[0].root_block_device[0].volume_type == "gp3"
    error_message = "encrypted 8 GiB gp3 root volume"
  }
  assert {
    condition     = var.qa_mail_enabled && strcontains(file("qa_mail_user_data.sh.tftpl"), "josepy==1.15.0 pyOpenSSL==24.2.1 cryptography==43.0.3")
    error_message = "certbot dependencies must stay pinned (an unpinned pyOpenSSL broke the first start)"
  }
}

run "enabled_network_exposure" {
  command = plan
  variables { qa_mail_enabled = true }
  plan_options {
    target = [
      aws_instance.qa_mail,
      aws_iam_role_policy.qa_mail,
      aws_iam_role_policy_attachment.qa_mail_ssm,
      aws_cloudwatch_metric_alarm.qa_mail_status,
      aws_cloudwatch_metric_alarm.qa_mail_runtime,
      aws_secretsmanager_secret.qa_mail,
    ]
  }

  assert {
    condition     = toset([for r in aws_security_group.qa_mail[0].ingress : r.from_port]) == toset([587, 993]) && alltrue([for r in aws_security_group.qa_mail[0].ingress : r.from_port == r.to_port && r.protocol == "tcp" && length(coalesce(r.ipv6_cidr_blocks, [])) == 0])
    error_message = "ingress is TCP 587 and 993 only, IPv4 only"
  }
  assert {
    condition     = toset([for r in aws_security_group.qa_mail[0].egress : r.from_port]) == toset([443, 53])
    error_message = "egress is 443 and 53 only"
  }
}

run "enabled_role_is_narrow" {
  command = plan
  variables { qa_mail_enabled = true }
  plan_options {
    target = [
      aws_instance.qa_mail,
      aws_iam_role_policy.qa_mail,
      aws_iam_role_policy_attachment.qa_mail_ssm,
      aws_cloudwatch_metric_alarm.qa_mail_status,
      aws_cloudwatch_metric_alarm.qa_mail_runtime,
      aws_secretsmanager_secret.qa_mail,
    ]
  }

  assert {
    condition     = contains(jsondecode(aws_iam_role_policy.qa_mail[0].policy).Statement[0].Condition["ForAllValues:StringEquals"]["route53:ChangeResourceRecordSetsNormalizedRecordNames"], "_acme-challenge.qa-mail.qa.example.org") && length(jsondecode(aws_iam_role_policy.qa_mail[0].policy).Statement[0].Condition["ForAllValues:StringEquals"]["route53:ChangeResourceRecordSetsNormalizedRecordNames"]) == 2
    error_message = "Route53 change limited to qa-mail and its _acme-challenge name"
  }
  assert {
    condition     = length([for s in jsondecode(aws_iam_role_policy.qa_mail[0].policy).Statement : s if s.Resource == "*"]) == 1 && [for s in jsondecode(aws_iam_role_policy.qa_mail[0].policy).Statement : s if s.Resource == "*"][0].Sid == "CertbotDiscovery"
    error_message = "only the certbot discovery statement may use Resource *"
  }
  assert {
    condition     = [for s in jsondecode(aws_iam_role_policy.qa_mail[0].policy).Statement : s if s.Sid == "OwnSecretOnly"][0].Resource == "arn:aws:secretsmanager:us-east-1:123456789012:secret:moose-email-qa/qa-mail-AbCdEf" && toset([for s in jsondecode(aws_iam_role_policy.qa_mail[0].policy).Statement : s if s.Sid == "OwnSecretOnly"][0].Action) == toset(["secretsmanager:GetSecretValue", "secretsmanager:PutSecretValue"])
    error_message = "secret grant is Get and Put on the single qa-mail secret"
  }
  assert {
    condition     = !strcontains(aws_iam_role_policy.qa_mail[0].policy, "ec2:")
    error_message = "no ec2 permission on the instance role"
  }
}

run "custom_hostname_overrides_the_default" {
  command = plan
  variables {
    qa_mail_enabled  = true
    qa_mail_hostname = "mailtest.acme.example"
  }
  plan_options {
    target = [aws_iam_role_policy.qa_mail]
  }

  assert {
    condition     = contains(jsondecode(aws_iam_role_policy.qa_mail[0].policy).Statement[0].Condition["ForAllValues:StringEquals"]["route53:ChangeResourceRecordSetsNormalizedRecordNames"], "mailtest.acme.example") && contains(jsondecode(aws_iam_role_policy.qa_mail[0].policy).Statement[0].Condition["ForAllValues:StringEquals"]["route53:ChangeResourceRecordSetsNormalizedRecordNames"], "_acme-challenge.mailtest.acme.example") && !strcontains(aws_iam_role_policy.qa_mail[0].policy, "qa-mail.")
    error_message = "qa_mail_hostname replaces qa-mail.<domain_name> in the Route53 record scope"
  }
}

run "rejects_a_malformed_hostname" {
  command = plan
  variables {
    qa_mail_enabled  = true
    qa_mail_hostname = "Not A Host"
  }
  plan_options {
    target = [aws_iam_role_policy.qa_mail]
  }
  expect_failures = [var.qa_mail_hostname]
}

run "secret_container_and_alarms" {
  command = plan
  variables { qa_mail_enabled = true }
  plan_options {
    target = [
      aws_instance.qa_mail,
      aws_iam_role_policy.qa_mail,
      aws_iam_role_policy_attachment.qa_mail_ssm,
      aws_cloudwatch_metric_alarm.qa_mail_status,
      aws_cloudwatch_metric_alarm.qa_mail_runtime,
      aws_secretsmanager_secret.qa_mail,
    ]
  }

  assert {
    condition     = length(aws_secretsmanager_secret.qa_mail) == 1 && length(aws_cloudwatch_metric_alarm.qa_mail_status) == 1 && length(aws_cloudwatch_metric_alarm.qa_mail_runtime) == 1
    error_message = "secret container and both alarms exist"
  }

  assert {
    condition     = aws_cloudwatch_metric_alarm.qa_mail_runtime[0].period == 3600 && aws_cloudwatch_metric_alarm.qa_mail_runtime[0].evaluation_periods == 12 && aws_cloudwatch_metric_alarm.qa_mail_runtime[0].datapoints_to_alarm == 12
    error_message = "runtime alarm fires after 12 consecutive running hours"
  }
}
