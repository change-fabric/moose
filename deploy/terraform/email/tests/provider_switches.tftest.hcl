# Plan-level checks for the per-tenant provider switches: Microsoft follows
# microsoft_enabled, and Proton is off without the Bridge gateway, where
# moose-email would not start with it on. TestProviderSwitchesReachTheFunctions
# (cmd/moose-email) checks that the functions merge these locals. No AWS calls:
# the provider is mocked.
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
  # Any readable file stands in for the zips; the plan only hashes it.
  email_zip_path    = "../../../README.md"
  calendar_zip_path = "../../../README.md"
}

run "defaults_turn_both_off" {
  command = plan
  plan_options {
    target = [module.email, module.calendar]
  }

  assert {
    condition     = local.microsoft_switch_env == { MOOSE_EMAIL_MICROSOFT_ENABLED = "false" }
    error_message = "microsoft_enabled=false must turn Microsoft off"
  }
  assert {
    condition     = local.proton_switch_env.MOOSE_EMAIL_PROTON_ENABLED == "false"
    error_message = "without the Bridge gateway moose-email must get MOOSE_EMAIL_PROTON_ENABLED=false"
  }
}

run "microsoft_enabled_turns_it_on" {
  command = plan
  variables {
    microsoft_enabled   = true
    microsoft_client_id = "00000000-0000-0000-0000-000000000000"
  }
  plan_options {
    target = [module.email, module.calendar]
  }

  assert {
    condition     = local.microsoft_switch_env == { MOOSE_EMAIL_MICROSOFT_ENABLED = "true" }
    error_message = "microsoft_enabled=true must turn Microsoft on"
  }
}

# moose-email does not start with Microsoft on and no client id, and that would
# take Gmail down with it, so the plan refuses it.
run "microsoft_enabled_needs_a_client_id" {
  command = plan
  variables { microsoft_enabled = true }
  plan_options {
    target = [module.email, module.calendar]
  }

  expect_failures = [var.microsoft_enabled]
}

run "bridge_leaves_proton_to_the_yaml" {
  command = plan
  variables {
    proton_bridge_enabled   = true
    proton_bridge_imap_host = "gateway"
    proton_bridge_smtp_host = "gateway"
  }
  plan_options {
    target = [module.email, module.calendar]
  }

  assert {
    condition     = length(local.proton_switch_env) == 0
    error_message = "with the gateway the bundled yaml decides whether Proton is on"
  }
}
