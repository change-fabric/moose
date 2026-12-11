# The account's GitHub OIDC provider already exists and is shared with other
# projects: it is looked up, never created.
data "aws_iam_openid_connect_provider" "github" {
  count = var.github_oidc_enabled ? 1 : 0

  url = "https://token.actions.githubusercontent.com"
}

# Deploy role for moose's GitHub Actions. It is trusted by the immutable
# repository id, not the repository name, so a renamed or recreated repository
# under the same name cannot assume it. It can only push new code to the two
# functions; infrastructure changes are applied by a person.
data "aws_iam_policy_document" "github_trust" {
  count = var.github_oidc_enabled ? 1 : 0

  statement {
    actions = ["sts:AssumeRoleWithWebIdentity"]

    principals {
      type        = "Federated"
      identifiers = [data.aws_iam_openid_connect_provider.github[0].arn]
    }

    condition {
      test     = "StringEquals"
      variable = "token.actions.githubusercontent.com:aud"
      values   = ["sts.amazonaws.com"]
    }

    condition {
      test     = "StringEquals"
      variable = "token.actions.githubusercontent.com:repository_id"
      values   = [var.github_repository_id]
    }

    # IAM requires a scoped sub claim on GitHub OIDC trust; only main may deploy.
    condition {
      test     = "StringEquals"
      variable = "token.actions.githubusercontent.com:sub"
      values   = [var.github_oidc_sub]
    }
  }
}

resource "aws_iam_role" "deploy" {
  count = var.github_oidc_enabled ? 1 : 0

  name               = "moose-email-${var.env}-deploy"
  assume_role_policy = data.aws_iam_policy_document.github_trust[0].json
}

data "aws_iam_policy_document" "deploy" {
  count = var.github_oidc_enabled ? 1 : 0

  statement {
    sid = "UpdateCode"
    actions = [
      "lambda:GetFunction",
      "lambda:UpdateFunctionCode",
      "lambda:PublishVersion",
    ]
    resources = [module.email.function_arn, module.calendar.function_arn, module.approver.function_arn, module.sweeper.function_arn]
  }
}

resource "aws_iam_role_policy" "deploy" {
  count = var.github_oidc_enabled ? 1 : 0

  name   = "update-function-code"
  role   = aws_iam_role.deploy[0].id
  policy = data.aws_iam_policy_document.deploy[0].json
}

moved {
  from = data.aws_iam_openid_connect_provider.github
  to   = data.aws_iam_openid_connect_provider.github[0]
}

moved {
  from = aws_iam_role.deploy
  to   = aws_iam_role.deploy[0]
}

moved {
  from = aws_iam_role_policy.deploy
  to   = aws_iam_role_policy.deploy[0]
}
