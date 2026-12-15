# The functions. Each role gets exactly what its service uses; only the
# approver role holds kms:Sign on the receipt key.

locals {
  # Merged into both the email and the calendar function: if they disagreed, one
  # server would hide accounts the other shows.
  microsoft_switch_env = { MOOSE_EMAIL_MICROSOFT_ENABLED = tostring(var.microsoft_enabled) }

  # The bundled yaml turns Proton on, and moose-email does not start with Proton
  # on and no gateway ports. Proton cannot work here without the gateway, so turn
  # it off.
  proton_switch_env = var.proton_bridge_enabled ? {} : { MOOSE_EMAIL_PROTON_ENABLED = "false" }
}

data "aws_iam_policy_document" "email" {
  statement {
    sid = "Table"
    actions = [
      "dynamodb:GetItem",
      "dynamodb:PutItem",
      "dynamodb:UpdateItem",
      "dynamodb:DeleteItem",
      "dynamodb:Query",
    ]
    resources = [aws_dynamodb_table.email.arn, "${aws_dynamodb_table.email.arn}/index/*"]
  }

  statement {
    sid       = "Seal"
    actions   = ["kms:GenerateDataKey", "kms:Decrypt"]
    resources = [aws_kms_key.data.arn]
  }

  # email_get_attachment streams into att/ and presigns the link; the sweeper
  # (its own role) deletes. The key above covers SSE-KMS on these objects.
  statement {
    sid       = "Attachments"
    actions   = ["s3:PutObject", "s3:GetObject", "s3:DeleteObject", "s3:AbortMultipartUpload"]
    resources = ["${aws_s3_bucket.attachments.arn}/att/*"]
  }

  statement {
    sid     = "Secrets"
    actions = ["secretsmanager:GetSecretValue"]
    resources = [
      aws_secretsmanager_secret.google_oauth.arn,
      aws_secretsmanager_secret.microsoft_oauth.arn,
      aws_secretsmanager_secret.service_hmac.arn,
    ]
  }

  # An approval event (send on approval) that fails after Lambda's retries is
  # parked here, and the approval_events_dead_letters alarm watches the queue.
  statement {
    sid       = "DeadLetter"
    actions   = ["sqs:SendMessage"]
    resources = [aws_sqs_queue.approval_events_dlq.arn]
  }

  # Proton Bridge over the tailnet (proton_bridge.tf): read exactly the two
  # OAuth parameters, and decrypt them only when a customer managed key seals
  # them. No statement while proton_bridge_enabled is false.
  dynamic "statement" {
    for_each = var.proton_bridge_enabled ? [1] : []
    content {
      sid       = "TailnetOAuthParameters"
      actions   = ["ssm:GetParameter"]
      resources = local.proton_bridge_param_arns
    }
  }

  dynamic "statement" {
    for_each = var.proton_bridge_enabled && var.proton_bridge_ssm_kms_key_arn != "" ? [1] : []
    content {
      sid       = "TailnetOAuthParametersKey"
      actions   = ["kms:Decrypt"]
      resources = [var.proton_bridge_ssm_kms_key_arn]
    }
  }
}

# Send on approval: the approver invokes moose-email asynchronously with the
# request id once an approval is committed. An event that still fails after
# Lambda's retries lands here; the sweeper (every minute) is the backstop that
# sends the approval anyway, so a dead letter is a bug to look at, not a lost
# send. moose-email has no Lambda-level async config of its own: with
# microsoft_enabled the staged-sweep config (no retries) applies to it, and the
# function-level dead-letter queue works either way.
resource "aws_sqs_queue" "approval_events_dlq" {
  name                      = "${local.email_name}-approval-events-dlq"
  message_retention_seconds = 1209600
  sqs_managed_sse_enabled   = true
}

module "email" {
  source = "../modules/lambda-service"

  name              = local.email_name
  zip_path          = var.email_zip_path
  policy_json       = data.aws_iam_policy_document.email.json
  api_execution_arn = aws_apigatewayv2_api.this.execution_arn
  memory_size       = 512

  dead_letter_enabled    = true
  dead_letter_target_arn = aws_sqs_queue.approval_events_dlq.arn

  # MOOSE_MICROSOFT_OAUTH_SECRET_ARN is the name internal/config reads. Setting
  # it does not enable Microsoft: local.microsoft_switch_env does.
  environment = merge({
    MOOSE_CONFIG                     = "/var/task/moose.yaml"
    MOOSE_ENV                        = "prod"
    MOOSE_DYNAMO_TABLE               = aws_dynamodb_table.email.name
    MOOSE_EMAIL_BASE_URL             = local.origin
    MOOSE_EMAIL_KMS_KEY_ID           = aws_kms_key.data.arn
    MOOSE_EMAIL_ATTACH_BUCKET        = aws_s3_bucket.attachments.bucket
    MOOSE_GOOGLE_OAUTH_SECRET_ARN    = aws_secretsmanager_secret.google_oauth.arn
    MOOSE_MICROSOFT_OAUTH_SECRET_ARN = aws_secretsmanager_secret.microsoft_oauth.arn
    MOOSE_EMAIL_OWNER                = var.owner
    MOOSE_EMAIL_RP_ID                = var.domain_name
    MOOSE_EMAIL_RECEIPT_PUBLIC_KEY   = data.aws_kms_public_key.receipt.public_key_pem
    MOOSE_EMAIL_APPROVER_SECRET_ARN  = aws_secretsmanager_secret.service_hmac.arn
    MOOSE_EMAIL_SEND_LIVE            = tostring(var.email_send_live)
    MOOSE_CALENDAR_INVITE_LIVE       = tostring(var.calendar_invite_live)
    # The SMTP and IMAP provider is on only where the QA mail host exists, and
    # may connect only to that host.
    MOOSE_EMAIL_SMTPIMAP_ENABLED       = tostring(var.qa_mail_enabled)
    MOOSE_EMAIL_SMTPIMAP_ALLOWED_HOSTS = var.qa_mail_enabled ? local.qa_mail_host : ""
    },
    local.microsoft_switch_env,
    var.microsoft_client_id == "" ? {} : { MOOSE_MICROSOFT_CLIENT_ID = var.microsoft_client_id },
    local.proton_bridge_env,
    local.proton_switch_env,
  )
}

#moose-calendar serves /calendar/mcp. The OAuth authorization server (and the
# protected-resource metadata for /calendar/mcp) stays in moose-email, so this
# role holds the account table, the data key that opens stored refresh tokens
# and the secrets the token refresh and the approver client need, and nothing
# else: no attachments bucket, no receipt signing key. Its function has no
# reserved concurrency: the account quota of 10 is shared and the API throttle
# bounds it.
data "aws_iam_policy_document" "calendar" {
  statement {
    sid = "Table"
    actions = [
      "dynamodb:GetItem",
      "dynamodb:PutItem",
      "dynamodb:UpdateItem",
      "dynamodb:DeleteItem",
      "dynamodb:Query",
    ]
    resources = [aws_dynamodb_table.email.arn, "${aws_dynamodb_table.email.arn}/index/*"]
  }

  statement {
    sid       = "Seal"
    actions   = ["kms:GenerateDataKey", "kms:Decrypt"]
    resources = [aws_kms_key.data.arn]
  }

  statement {
    sid     = "Secrets"
    actions = ["secretsmanager:GetSecretValue"]
    resources = [
      aws_secretsmanager_secret.google_oauth.arn,
      aws_secretsmanager_secret.microsoft_oauth.arn,
      aws_secretsmanager_secret.service_hmac.arn,
    ]
  }
}

module "calendar" {
  source = "../modules/lambda-service"

  name              = local.calendar_name
  zip_path          = var.calendar_zip_path
  policy_json       = data.aws_iam_policy_document.calendar.json
  api_execution_arn = aws_apigatewayv2_api.this.execution_arn
  memory_size       = 512

  # The same account table, origin and Microsoft switch as moose-email. The
  # calendar resource is switched by the bundled moose.yaml
  # (deploy/lambda/moose-calendar.yaml), not by these variables.
  environment = merge({
    MOOSE_CONFIG                     = "/var/task/moose.yaml"
    MOOSE_ENV                        = "prod"
    MOOSE_DYNAMO_TABLE               = aws_dynamodb_table.email.name
    MOOSE_EMAIL_BASE_URL             = local.origin
    MOOSE_EMAIL_KMS_KEY_ID           = aws_kms_key.data.arn
    MOOSE_GOOGLE_OAUTH_SECRET_ARN    = aws_secretsmanager_secret.google_oauth.arn
    MOOSE_MICROSOFT_OAUTH_SECRET_ARN = aws_secretsmanager_secret.microsoft_oauth.arn
    MOOSE_EMAIL_OWNER                = var.owner
    MOOSE_EMAIL_RP_ID                = var.domain_name
    MOOSE_EMAIL_RECEIPT_PUBLIC_KEY   = data.aws_kms_public_key.receipt.public_key_pem
    MOOSE_EMAIL_APPROVER_SECRET_ARN  = aws_secretsmanager_secret.service_hmac.arn
    MOOSE_EMAIL_SEND_LIVE            = tostring(var.email_send_live)
    MOOSE_CALENDAR_INVITE_LIVE       = tostring(var.calendar_invite_live)
    },
    local.microsoft_switch_env,
    var.microsoft_client_id == "" ? {} : { MOOSE_MICROSOFT_CLIENT_ID = var.microsoft_client_id },
  )
}

data "aws_iam_policy_document" "approver" {
  statement {
    sid = "Table"
    actions = [
      "dynamodb:GetItem",
      "dynamodb:PutItem",
      "dynamodb:UpdateItem",
      "dynamodb:DeleteItem",
      "dynamodb:Query",
    ]
    resources = [aws_dynamodb_table.approver.arn, "${aws_dynamodb_table.approver.arn}/index/*"]
  }

  # The workspace-session revocation check reads moose-email's WSREV# rows
  # directly (one GetItem per request) instead of calling moose-email over
  # HTTPS. Read only, and only those rows; sign-out still writes through
  # moose-email.
  statement {
    sid       = "ReadSessionRevocations"
    actions   = ["dynamodb:GetItem"]
    resources = [aws_dynamodb_table.email.arn]

    condition {
      test     = "ForAllValues:StringLike"
      variable = "dynamodb:LeadingKeys"
      values   = ["WSREV#*"]
    }
  }

  statement {
    sid       = "Seal"
    actions   = ["kms:GenerateDataKey", "kms:Decrypt"]
    resources = [aws_kms_key.preview.arn]
  }

  statement {
    sid       = "SignReceipts"
    actions   = ["kms:Sign", "kms:GetPublicKey"]
    resources = [aws_kms_key.receipt.arn]
  }

  statement {
    sid       = "Secrets"
    actions   = ["secretsmanager:GetSecretValue"]
    resources = [aws_secretsmanager_secret.service_hmac.arn]
  }

  # Send on approval: once an approval is committed the approver invokes
  # moose-email (an event carrying only the request id). That function and no
  # other.
  statement {
    sid       = "InvokeEmail"
    actions   = ["lambda:InvokeFunction"]
    resources = [module.email.function_arn]
  }
}

module "approver" {
  source = "../modules/lambda-service"

  name              = local.approver_name
  zip_path          = var.approver_zip_path
  policy_json       = data.aws_iam_policy_document.approver.json
  api_execution_arn = aws_apigatewayv2_api.this.execution_arn

  environment = {
    MOOSE_CONFIG                    = "/var/task/moose.yaml"
    MOOSE_ENV                       = "prod"
    MOOSE_DYNAMO_TABLE              = aws_dynamodb_table.approver.name
    MOOSE_APPROVER_RP_ID            = var.domain_name
    MOOSE_APPROVER_ORIGIN           = local.origin
    MOOSE_APPROVER_OWNER            = var.owner
    MOOSE_APPROVER_SIGNING_KEY_ID   = aws_kms_key.receipt.arn
    MOOSE_APPROVER_KMS_KEY_ID       = aws_kms_key.preview.arn
    MOOSE_APPROVER_HMAC_SECRET_ARN  = aws_secretsmanager_secret.service_hmac.arn
    MOOSE_APPROVER_REVOCATION_TABLE = aws_dynamodb_table.email.name
    MOOSE_APPROVER_EMAIL_FUNCTION   = module.email.function_name
  }
}

# The approver also runs its expiry sweep on a schedule (it deletes the sealed
# previews of lapsed requests). A scheduled event carries a detail-type, which
# the handler recognizes.
resource "aws_cloudwatch_event_rule" "approver_sweep" {
  name                = "${local.approver_name}-sweep"
  description         = "Expire overdue approval requests and delete their previews"
  schedule_expression = "rate(15 minutes)"
}

resource "aws_cloudwatch_event_target" "approver_sweep" {
  rule = aws_cloudwatch_event_rule.approver_sweep.name
  arn  = module.approver.function_arn
}

resource "aws_lambda_permission" "approver_sweep" {
  statement_id  = "AllowSweepSchedule"
  action        = "lambda:InvokeFunction"
  function_name = module.approver.function_name
  principal     = "events.amazonaws.com"
  source_arn    = aws_cloudwatch_event_rule.approver_sweep.arn
}

# ---- staged Microsoft sends (only when microsoft_enabled) ----
#
# Reconciling a staged Microsoft send needs a provider: the data key that opens
# stored tokens and the Microsoft secret. moose-email already holds both, so
# this schedule invokes it (a scheduled event runs the staged-send sweep, not
# HTTP) and no role gains a grant. The sweeper Lambda still skips these rows.
# cmd/moose-email/schedule_tf_test.go checks every resource here is counted on
# var.microsoft_enabled.
resource "aws_cloudwatch_event_rule" "email_staged_sweep" {
  count = var.microsoft_enabled ? 1 : 0

  name                = "${local.email_name}-staged-sweep"
  description         = "Reconcile staged Microsoft sends"
  schedule_expression = "rate(15 minutes)"
}

resource "aws_cloudwatch_event_target" "email_staged_sweep" {
  count = var.microsoft_enabled ? 1 : 0

  rule = aws_cloudwatch_event_rule.email_staged_sweep[0].name
  arn  = module.email.function_arn

  # EventBridge's own delivery retries are separate from Lambda's: a failed
  # delivery is dropped, never late (60 seconds is the minimum age).
  retry_policy {
    maximum_retry_attempts       = 0
    maximum_event_age_in_seconds = 60
  }
}

resource "aws_lambda_permission" "email_staged_sweep" {
  count = var.microsoft_enabled ? 1 : 0

  statement_id  = "AllowStagedSweepSchedule"
  action        = "lambda:InvokeFunction"
  function_name = module.email.function_name
  principal     = "events.amazonaws.com"
  source_arn    = aws_cloudwatch_event_rule.email_staged_sweep[0].arn
}

# The schedule is the only async invoker of moose-email (API Gateway invokes it
# synchronously, which this config does not touch). A failed sweep is not
# retried: the next run is 15 minutes away, and retries would overlap it.
resource "aws_lambda_function_event_invoke_config" "email_staged_sweep" {
  count = var.microsoft_enabled ? 1 : 0

  function_name                = module.email.function_name
  maximum_retry_attempts       = 0
  maximum_event_age_in_seconds = 60
}

# A staged row whose account is missing or disabled stays staged until someone
# looks. In-flight skips (claimed, inside the reconcile gap) are not counted.
resource "aws_cloudwatch_metric_alarm" "staged_sends_account_unavailable" {
  count = var.microsoft_enabled ? 1 : 0

  alarm_name          = "${local.email_name}-staged-sends-account-unavailable"
  alarm_description   = "The scheduled staged-send sweep found a row whose account is missing or disabled. Check the account, then run moose-email sweep-sends."
  namespace           = "Moose/Sends"
  metric_name         = "StagedSendsAccountUnavailable"
  dimensions          = { FunctionName = module.email.function_name }
  statistic           = "Maximum"
  period              = 900
  evaluation_periods  = 1
  threshold           = 0
  comparison_operator = "GreaterThanThreshold"
  treat_missing_data  = "notBreaching"
  alarm_actions       = [aws_sns_topic.alerts.arn]
  ok_actions          = [aws_sns_topic.alerts.arn]
}

# The account alarm above and the errors alarm below treat missing data as fine, so a sweep that never runs is
# silent there. Every run publishes StagedSweepRuns = 1; two empty 15 minute
# periods mean the schedule or its delivery is broken (shape of sweeper_silent).
resource "aws_cloudwatch_metric_alarm" "staged_sweep_silent" {
  count = var.microsoft_enabled ? 1 : 0

  alarm_name          = "${local.email_name}-staged-sweep-silent"
  alarm_description   = "The scheduled staged-send sweep has not run for 30 minutes. Check the ${local.email_name}-staged-sweep rule and the moose-email log group."
  namespace           = "Moose/Sends"
  metric_name         = "StagedSweepRuns"
  dimensions          = { FunctionName = module.email.function_name }
  statistic           = "Sum"
  period              = 900
  evaluation_periods  = 2
  datapoints_to_alarm = 2
  threshold           = 1
  comparison_operator = "LessThanThreshold"
  treat_missing_data  = "breaching"
  alarm_actions       = [aws_sns_topic.alerts.arn]
  ok_actions          = [aws_sns_topic.alerts.arn]
}

# A row the sweep failed on (a provider or store error). The invocation also
# fails, which the email Errors alarm sees.
resource "aws_cloudwatch_metric_alarm" "staged_sends_errors" {
  count = var.microsoft_enabled ? 1 : 0

  alarm_name          = "${local.email_name}-staged-sends-errors"
  alarm_description   = "The scheduled staged-send sweep failed on a row. Check the moose-email log group for 'sweep'."
  namespace           = "Moose/Sends"
  metric_name         = "StagedSendsErrors"
  dimensions          = { FunctionName = module.email.function_name }
  statistic           = "Maximum"
  period              = 900
  evaluation_periods  = 1
  threshold           = 0
  comparison_operator = "GreaterThanThreshold"
  treat_missing_data  = "notBreaching"
  alarm_actions       = [aws_sns_topic.alerts.arn]
  ok_actions          = [aws_sns_topic.alerts.arn]
}
