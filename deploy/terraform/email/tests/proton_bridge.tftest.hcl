# Plan-level checks for the Proton Bridge tailnet wiring: the SSM read access and
# the gateway environment exist only when proton_bridge_enabled is true. The
# on/off switch itself is in provider_switches.tftest.hcl. No AWS calls: the provider is mocked.
mock_provider "aws" {
  mock_data "aws_caller_identity" {
    defaults = { account_id = "123456789012" }
  }
  mock_data "aws_iam_policy_document" {
    defaults = { json = "{\"Version\":\"2012-10-17\",\"Statement\":[]}" }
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
  # Any readable file stands in for the zip; the plan only hashes it.
  email_zip_path = "../../../README.md"
}

run "disabled_adds_no_iam_and_no_env" {
  command = plan
  variables { proton_bridge_enabled = false }
  plan_options {
    target = [data.aws_iam_policy_document.email, module.email]
  }

  assert {
    condition     = length(local.proton_bridge_env) == 0
    error_message = "proton_bridge_enabled=false must add no tailnet or gateway variable"
  }
  assert {
    condition     = length([for s in data.aws_iam_policy_document.email.statement : s.sid if startswith(s.sid, "TailnetOAuth")]) == 0
    error_message = "proton_bridge_enabled=false must add no tailnet IAM statement"
  }
}

run "enabled_adds_only_the_two_parameters" {
  command = plan
  variables {
    proton_bridge_enabled   = true
    proton_bridge_imap_host = "gateway"
    proton_bridge_smtp_host = "gateway"
  }
  plan_options {
    target = [data.aws_iam_policy_document.email, module.email]
  }

  assert {
    condition     = local.proton_bridge_env.MOOSE_EMAIL_PROTON_TAILNET == "true" && local.proton_bridge_env.MOOSE_EMAIL_PROTON_IMAP_PORT == "1143" && local.proton_bridge_env.MOOSE_EMAIL_PROTON_SMTP_PORT == "1025" && local.proton_bridge_env.MOOSE_EMAIL_PROTON_IMAP_SECURITY == "starttls" && local.proton_bridge_env.MOOSE_EMAIL_PROTON_SMTP_HOST == "gateway"
    error_message = "enabled sets the tailnet flag, the gateway hosts, the default ports and starttls"
  }
  assert {
    condition     = alltrue([for k, v in local.proton_bridge_env : !can(regex("(?i)secret_value|tskey", v))]) && !contains(keys(local.proton_bridge_env), "TS_AUTHKEY")
    error_message = "the environment carries parameter names only, never a credential"
  }
  assert {
    condition     = length([for s in data.aws_iam_policy_document.email.statement : s if s.sid == "TailnetOAuthParameters" && toset(s.actions) == toset(["ssm:GetParameter"]) && length(s.resources) == 2 && alltrue([for r in s.resources : startswith(r, "arn:aws:ssm:") && strcontains(r, ":parameter/moose/tailscale/TAILSCALE_LAMBDA_OAUTH_CLIENT_")])]) == 1
    error_message = "exactly one statement, ssm:GetParameter on the two tailscale OAuth parameters"
  }
  assert {
    condition     = length([for s in data.aws_iam_policy_document.email.statement : s.sid if s.sid == "TailnetOAuthParametersKey"]) == 0
    error_message = "no kms:Decrypt statement unless a customer managed key is named"
  }
}

run "enabled_with_customer_key_adds_decrypt_on_that_key_only" {
  command = plan
  variables {
    proton_bridge_enabled         = true
    proton_bridge_imap_host       = "gateway"
    proton_bridge_smtp_host       = "gateway"
    proton_bridge_ssm_kms_key_arn = "arn:aws:kms:us-east-1:123456789012:key/00000000-0000-0000-0000-000000000000"
  }
  plan_options {
    target = [data.aws_iam_policy_document.email, module.email]
  }

  assert {
    condition     = length([for s in data.aws_iam_policy_document.email.statement : s if s.sid == "TailnetOAuthParametersKey" && toset(s.actions) == toset(["kms:Decrypt"]) && length(s.resources) == 1]) == 1
    error_message = "kms:Decrypt only on the named key"
  }
}

run "enabled_without_gateway_hosts_is_flagged" {
  command = plan
  variables { proton_bridge_enabled = true }
  plan_options {
    target = [data.aws_iam_policy_document.email, module.email]
  }
  expect_failures = [var.proton_bridge_enabled]
}
