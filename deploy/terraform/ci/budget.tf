# Monthly budget over the Project=<project_tag> cost allocation tag. Notices at
# 50, 80 and 100 percent of ACTUAL spend go to the SNS topic and the addresses.
# At 100 percent the budget action attaches an explicit deny on starting builds
# to the invoker role; it stays until someone reverses the action. Billing data
# lags by hours, so spend can pass the cap by what runs in that window (at most
# concurrent_build_limit builds of build_timeout_minutes each).

resource "aws_sns_topic" "budget" {
  name = "${var.name}-budget"
}

resource "aws_sns_topic_policy" "budget" {
  arn = aws_sns_topic.budget.arn
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Sid       = "BudgetsPublish"
      Effect    = "Allow"
      Principal = { Service = "budgets.amazonaws.com" }
      Action    = "sns:Publish"
      Resource  = aws_sns_topic.budget.arn
      Condition = { StringEquals = { "aws:SourceAccount" = local.account_id } }
    }]
  })
}

resource "aws_budgets_budget" "ci" {
  name         = var.name
  budget_type  = "COST"
  limit_amount = tostring(var.budget_limit_usd)
  limit_unit   = "USD"
  time_unit    = "MONTHLY"

  cost_filter {
    name   = "TagKeyValue"
    values = [format("user:Project$%s", var.project_tag)]
  }

  dynamic "notification" {
    for_each = [50, 80, 100]
    content {
      comparison_operator        = "GREATER_THAN"
      threshold                  = notification.value
      threshold_type             = "PERCENTAGE"
      notification_type          = "ACTUAL"
      subscriber_email_addresses = var.budget_emails
      subscriber_sns_topic_arns  = [aws_sns_topic.budget.arn]
    }
  }

  depends_on = [aws_sns_topic_policy.budget]
}

resource "aws_iam_policy" "stop" {
  name        = "${var.name}-budget-stop"
  description = "Attached to ${var.name}-invoker by the budget action at 100 percent: no new builds."
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Sid      = "BudgetCapReached"
      Effect   = "Deny"
      Action   = ["codebuild:StartBuild", "codebuild:StartBuildBatch", "codebuild:RetryBuild", "codebuild:RetryBuildBatch"]
      Resource = "*"
    }]
  })
}

# The role AWS Budgets assumes to run the action: it may attach and detach the
# stop policy on the invoker role and nothing else.
resource "aws_iam_role" "budget_action" {
  name = "${var.name}-budget-action"
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { Service = "budgets.amazonaws.com" }
      Action    = "sts:AssumeRole"
      Condition = { StringEquals = { "aws:SourceAccount" = local.account_id } }
    }]
  })
}

resource "aws_iam_role_policy" "budget_action" {
  name = "attach-stop"
  role = aws_iam_role.budget_action.id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Action    = ["iam:AttachRolePolicy", "iam:DetachRolePolicy"]
      Resource  = aws_iam_role.invoker.arn
      Condition = { ArnEquals = { "iam:PolicyARN" = aws_iam_policy.stop.arn } }
    }]
  })
}

resource "aws_budgets_budget_action" "stop" {
  budget_name        = aws_budgets_budget.ci.name
  action_type        = "APPLY_IAM_POLICY"
  approval_model     = "AUTOMATIC"
  notification_type  = "ACTUAL"
  execution_role_arn = aws_iam_role.budget_action.arn

  action_threshold {
    action_threshold_type  = "PERCENTAGE"
    action_threshold_value = 100
  }

  definition {
    iam_action_definition {
      policy_arn = aws_iam_policy.stop.arn
      roles      = [aws_iam_role.invoker.name]
    }
  }

  subscriber {
    subscription_type = "SNS"
    address           = aws_sns_topic.budget.arn
  }

  depends_on = [aws_iam_role_policy.budget_action]
}
