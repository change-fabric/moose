# Shared agent inbox: one DynamoDB table, one arm64 Lambda behind a Function
# URL, one HMAC signing secret per party. Secret values are never set here, so
# they never enter state: scripts/agent-inbox-rotate writes them.
#
# Build first: make lambda-agent-inbox
# Backend: copy backend.tf.example to backend.tf.

terraform {
  required_version = ">= 1.10"
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 6.20"
    }
  }
}

variable "region" {
  type    = string
  default = "us-east-1"
}

variable "aws_profile" {
  type    = string
  default = "change-fabric"
}

variable "parties" {
  type    = list(string)
  default = ["patrick", "conner", "dryrun"]
}

variable "policy" {
  description = "Optional allow-list (agentinbox.Policy). Empty means open among parties: a party with no read entry polls every role; a doc with no doc_write entry (and no \"*\" entry) is writable by every party. Sends and doc reads are always open."
  type = object({
    read      = map(list(string))
    doc_write = map(list(string))
  })
  default = {
    read      = {}
    doc_write = {}
  }
}

variable "lambda_zip" {
  type    = string
  default = "../../../dist/moose-agent-inbox.zip"
}

provider "aws" {
  region  = var.region
  profile = var.aws_profile
  default_tags {
    tags = {
      Project   = "moose"
      Component = "agent-inbox"
      ManagedBy = "terraform"
    }
  }
}

resource "aws_dynamodb_table" "inbox" {
  name         = "moose-agent-inbox"
  billing_mode = "PAY_PER_REQUEST"
  hash_key     = "pk"
  range_key    = "sk"

  attribute {
    name = "pk"
    type = "S"
  }
  attribute {
    name = "sk"
    type = "S"
  }
  ttl {
    attribute_name = "ttl"
    enabled        = true
  }
  server_side_encryption {
    enabled = true
  }
  point_in_time_recovery {
    enabled = false
  }
}

resource "aws_secretsmanager_secret" "party" {
  for_each                = toset(var.parties)
  name                    = "moose/agent-inbox/secret/${each.key}"
  description             = "HMAC signing secret for agent-inbox party ${each.key}"
  recovery_window_in_days = 7
}

data "aws_iam_policy_document" "assume" {
  statement {
    actions = ["sts:AssumeRole"]
    principals {
      type        = "Service"
      identifiers = ["lambda.amazonaws.com"]
    }
  }
}

resource "aws_iam_role" "fn" {
  name               = "moose-agent-inbox"
  assume_role_policy = data.aws_iam_policy_document.assume.json
}

data "aws_iam_policy_document" "fn" {
  statement {
    actions   = ["dynamodb:PutItem", "dynamodb:Query", "dynamodb:UpdateItem"]
    resources = [aws_dynamodb_table.inbox.arn]
  }
  statement {
    actions   = ["secretsmanager:GetSecretValue"]
    resources = [for s in aws_secretsmanager_secret.party : s.arn]
  }
  statement {
    actions   = ["logs:CreateLogStream", "logs:PutLogEvents"]
    resources = ["${aws_cloudwatch_log_group.fn.arn}:*"]
  }
}

resource "aws_iam_role_policy" "fn" {
  role   = aws_iam_role.fn.id
  policy = data.aws_iam_policy_document.fn.json
}

resource "aws_cloudwatch_log_group" "fn" {
  name              = "/aws/lambda/moose-agent-inbox"
  retention_in_days = 14
}

resource "aws_lambda_function" "fn" {
  function_name    = "moose-agent-inbox"
  role             = aws_iam_role.fn.arn
  runtime          = "provided.al2023"
  handler          = "bootstrap"
  architectures    = ["arm64"]
  filename         = var.lambda_zip
  source_code_hash = filebase64sha256(var.lambda_zip)
  memory_size      = 128
  timeout          = 10
  # Caps spend and blast radius: a flood queues as 429s instead of scaling.
  reserved_concurrent_executions = 5

  environment {
    variables = {
      INBOX_TABLE         = aws_dynamodb_table.inbox.name
      INBOX_POLICY        = jsonencode(var.policy)
      INBOX_TOKEN_SECRETS = join(",", [for p, s in aws_secretsmanager_secret.party : "${p}=${s.arn}"])
    }
  }
  depends_on = [aws_cloudwatch_log_group.fn, aws_iam_role_policy.fn]
}

# Auth is in the function (HMAC per party); Function URLs are HTTPS only.
resource "aws_lambda_function_url" "fn" {
  function_name      = aws_lambda_function.fn.function_name
  authorization_type = "NONE"
}

# A NONE-auth Function URL still needs a resource policy allowing the public
# principal. AWS now also requires lambda:InvokeFunction; that grant is
# conditioned on lambda:InvokedViaFunctionUrl, so it cannot be used to invoke
# the function directly.
resource "aws_lambda_permission" "url" {
  statement_id           = "FunctionURLAllowPublicAccess"
  action                 = "lambda:InvokeFunctionUrl"
  function_name          = aws_lambda_function.fn.function_name
  principal              = "*"
  function_url_auth_type = "NONE"
}

resource "aws_lambda_permission" "invoke_via_url" {
  statement_id             = "FunctionURLAllowInvokeViaUrl"
  action                   = "lambda:InvokeFunction"
  function_name            = aws_lambda_function.fn.function_name
  principal                = "*"
  invoked_via_function_url = true
}

output "url" {
  value = aws_lambda_function_url.fn.function_url
}

output "secret_names" {
  value = { for p, s in aws_secretsmanager_secret.party : p => s.name }
}
