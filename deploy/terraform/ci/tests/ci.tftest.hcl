# Plan-level checks for the remote CI root. No AWS calls: the provider is mocked.
mock_provider "aws" {
  mock_data "aws_caller_identity" {
    defaults = { account_id = "123456789012" }
  }
}

# ARNs are computed; the policies embed them, so pin them at plan time.
override_resource {
  target          = aws_iam_role.invoker
  override_during = plan
  values          = { arn = "arn:aws:iam::123456789012:role/moose-remote-ci-invoker" }
}
override_resource {
  target          = aws_iam_policy.stop
  override_during = plan
  values          = { arn = "arn:aws:iam::123456789012:policy/moose-remote-ci-budget-stop" }
}
override_resource {
  target          = aws_codebuild_project.ci
  override_during = plan
  values          = { arn = "arn:aws:codebuild:us-east-1:123456789012:project/moose-remote-ci" }
}
override_resource {
  target          = aws_cloudwatch_log_group.ci
  override_during = plan
  values          = { arn = "arn:aws:logs:us-east-1:123456789012:log-group:/aws/codebuild/moose-remote-ci" }
}
override_resource {
  target          = aws_sns_topic.budget
  override_during = plan
  values          = { arn = "arn:aws:sns:us-east-1:123456789012:moose-remote-ci-budget" }
}

variables {
  aws_profile            = "test"
  budget_emails          = ["a@example.org"]
  invoker_principal_arns = ["arn:aws:iam::123456789012:role/example-*"]
}

run "project_limits" {
  command = plan

  assert {
    condition     = aws_codebuild_project.ci.build_timeout == 30 && aws_codebuild_project.ci.queued_timeout == 5 && aws_codebuild_project.ci.concurrent_build_limit == 2
    error_message = "the project must stop builds at 30 minutes, drop queued ones at 5 and run at most 2"
  }
  assert {
    condition     = length(aws_codebuild_project.ci.vpc_config) == 0
    error_message = "no VPC: a VPC build needs a NAT gateway for the internet"
  }
  assert {
    condition     = aws_codebuild_project.ci.environment[0].privileged_mode == true && aws_codebuild_project.ci.environment[0].compute_type == "BUILD_GENERAL1_LARGE" && aws_codebuild_project.ci.environment[0].type == "ARM_CONTAINER"
    error_message = "privileged (docker) ARM large by default"
  }
  assert {
    condition     = aws_codebuild_project.ci.source[0].buildspec == "deploy/ci/buildspec.yml" && length(aws_codebuild_project.ci.environment[0].environment_variable) == 0
    error_message = "the buildspec is the in-repo one and the project carries no environment variables (no secrets)"
  }
  assert {
    condition     = aws_cloudwatch_log_group.ci.retention_in_days == 14
    error_message = "build logs keep 14 days"
  }
  assert {
    condition     = output.price_per_minute_usd == 0.015
    error_message = "ARM large is 0.015 USD per minute in the price table"
  }
}

run "rate_follows_compute" {
  command = plan
  variables {
    environment_type = "LINUX_CONTAINER"
    compute_type     = "BUILD_GENERAL1_LARGE"
  }
  assert {
    condition     = output.price_per_minute_usd == 0.02 && aws_codebuild_project.ci.environment[0].image == "aws/codebuild/amazonlinux-x86_64-standard:5.0"
    error_message = "x86 large is 0.02 USD per minute on the x86 image"
  }
}

run "bucket_hygiene" {
  command = plan

  assert {
    condition     = aws_s3_bucket_public_access_block.ci.block_public_acls && aws_s3_bucket_public_access_block.ci.block_public_policy && aws_s3_bucket_public_access_block.ci.ignore_public_acls && aws_s3_bucket_public_access_block.ci.restrict_public_buckets
    error_message = "the bucket blocks all public access"
  }
  assert {
    condition     = one([for r in aws_s3_bucket_lifecycle_configuration.ci.rule : r.expiration[0].days if r.filter[0].prefix == "src/"]) == 1 && one([for r in aws_s3_bucket_lifecycle_configuration.ci.rule : r.expiration[0].days if r.filter[0].prefix == "artifacts/"]) == 7
    error_message = "source zips expire after 1 day, artifacts after 7"
  }
  assert {
    condition     = jsondecode(aws_s3_bucket_policy.ci.policy).Statement[0].Condition.Bool["aws:SecureTransport"] == "false" && jsondecode(aws_s3_bucket_policy.ci.policy).Statement[0].Effect == "Deny"
    error_message = "the bucket denies non-TLS requests"
  }
  assert {
    condition     = one(one(aws_s3_bucket_server_side_encryption_configuration.ci.rule).apply_server_side_encryption_by_default).sse_algorithm == "AES256"
    error_message = "the bucket encrypts at rest"
  }
}

run "budget_cap" {
  command = plan

  assert {
    condition     = tonumber(aws_budgets_budget.ci.limit_amount) == 20 && tolist(one(aws_budgets_budget.ci.cost_filter).values) == tolist(["user:Project$moose-ci"])
    error_message = "a 20 USD monthly budget over Project=moose-ci"
  }
  assert {
    condition     = toset([for n in aws_budgets_budget.ci.notification : n.threshold]) == toset([50, 80, 100]) && alltrue([for n in aws_budgets_budget.ci.notification : n.notification_type == "ACTUAL" && length(n.subscriber_sns_topic_arns) == 1])
    error_message = "ACTUAL notices at 50, 80 and 100 percent to the SNS topic"
  }
  assert {
    condition     = aws_budgets_budget_action.stop.approval_model == "AUTOMATIC" && aws_budgets_budget_action.stop.action_type == "APPLY_IAM_POLICY" && aws_budgets_budget_action.stop.action_threshold[0].action_threshold_value == 100
    error_message = "at 100 percent the action applies the stop policy without approval"
  }
  assert {
    condition     = aws_budgets_budget_action.stop.definition[0].iam_action_definition[0].roles == toset(["moose-remote-ci-invoker"])
    error_message = "the stop policy lands on the invoker role"
  }
  assert {
    condition     = contains(jsondecode(aws_iam_policy.stop.policy).Statement[0].Action, "codebuild:StartBuild") && jsondecode(aws_iam_policy.stop.policy).Statement[0].Effect == "Deny"
    error_message = "the stop policy is an explicit deny on StartBuild"
  }
}

run "invoker_scope" {
  command = plan

  assert {
    condition     = jsondecode(aws_iam_role.invoker.assume_role_policy).Statement[0].Condition.ArnLike["aws:PrincipalArn"] == ["arn:aws:iam::123456789012:role/example-*"]
    error_message = "only invoker_principal_arns may assume the invoker"
  }
  assert {
    condition     = contains([for s in jsondecode(aws_iam_role_policy.invoker.policy).Statement : try(keys(s.Condition.Null)[0], "") if s.Effect == "Deny"], "codebuild:source.buildspec") && contains([for s in jsondecode(aws_iam_role_policy.invoker.policy).Statement : try(keys(s.Condition.Null)[0], "") if s.Effect == "Deny"], "codebuild:environment.computeType")
    error_message = "the invoker may not override the buildspec or the compute type"
  }
  assert {
    condition     = alltrue([for s in jsondecode(aws_iam_role_policy.build.policy).Statement : !contains(flatten([s.Action]), "secretsmanager:GetSecretValue") && !contains(flatten([s.Action]), "sts:AssumeRole")])
    error_message = "the build role reaches no secrets and assumes nothing"
  }
}
