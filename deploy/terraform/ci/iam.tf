# Build role: write its own logs, read source zips, write artifacts. Nothing
# else: no secrets, no other AWS API is reachable from a build.
resource "aws_iam_role" "build" {
  name = "${var.name}-build"
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { Service = "codebuild.amazonaws.com" }
      Action    = "sts:AssumeRole"
      Condition = { StringEquals = { "aws:SourceAccount" = local.account_id } }
    }]
  })
}

resource "aws_iam_role_policy" "build" {
  name = "build"
  role = aws_iam_role.build.id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Sid      = "Logs"
        Effect   = "Allow"
        Action   = ["logs:CreateLogStream", "logs:PutLogEvents"]
        Resource = "${aws_cloudwatch_log_group.ci.arn}:*"
      },
      {
        Sid      = "ReadSource"
        Effect   = "Allow"
        Action   = ["s3:GetObject", "s3:GetObjectVersion"]
        Resource = "${local.bucket_arn}/src/*"
      },
      {
        Sid      = "WriteArtifacts"
        Effect   = "Allow"
        Action   = ["s3:PutObject"]
        Resource = "${local.bucket_arn}/artifacts/*"
      },
      {
        Sid      = "BucketLocation"
        Effect   = "Allow"
        Action   = ["s3:GetBucketAcl", "s3:GetBucketLocation"]
        Resource = local.bucket_arn
      },
    ]
  })
}

# Invoker role: what scripts/remote-ci assumes. It may start builds of this one
# project, but not with an override of the buildspec, image, compute type,
# privileged mode, service role, artifacts, cache or logs, nor with a source
# outside src/ or an environment variable other than the REMOTE_CI_* three.
resource "aws_iam_role" "invoker" {
  name                 = "${var.name}-invoker"
  max_session_duration = 3600
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { AWS = "arn:aws:iam::${local.account_id}:root" }
      Action    = "sts:AssumeRole"
      Condition = { ArnLike = { "aws:PrincipalArn" = var.invoker_principal_arns } }
    }]
  })
}

locals {
  # StartBuild request fields the invoker may not set (Null false = present).
  denied_overrides = [
    "codebuild:source.buildspec",
    "codebuild:environment.computeType",
    "codebuild:environment.image",
    "codebuild:environment.type",
    "codebuild:environment.privilegedMode",
    "codebuild:serviceRole",
    "codebuild:artifacts",
    "codebuild:cache",
    "codebuild:logsConfig",
  ]
  allowed_env_names = ["REMOTE_CI_TARGET", "REMOTE_CI_SHARD", "REMOTE_CI_COMMIT"]
}

resource "aws_iam_role_policy" "invoker" {
  name = "invoke"
  role = aws_iam_role.invoker.id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = concat(
      [
        {
          Sid      = "Builds"
          Effect   = "Allow"
          Action   = ["codebuild:StartBuild", "codebuild:BatchGetBuilds", "codebuild:StopBuild"]
          Resource = aws_codebuild_project.ci.arn
        },
        {
          Sid       = "SourceOnlyUnderSrc"
          Effect    = "Deny"
          Action    = "codebuild:StartBuild"
          Resource  = "*"
          Condition = { StringNotLike = { "codebuild:source.location" = "${local.bucket}/src/*" } }
        },
        {
          Sid       = "OnlyRemoteCiVariables"
          Effect    = "Deny"
          Action    = "codebuild:StartBuild"
          Resource  = "*"
          Condition = { "ForAnyValue:StringNotEquals" = { "codebuild:environment.environmentVariables.name" = local.allowed_env_names } }
        },
      ],
      [for i, k in local.denied_overrides : {
        Sid       = "NoOverride${i}"
        Effect    = "Deny"
        Action    = "codebuild:StartBuild"
        Resource  = "*"
        Condition = { Null = { (k) = "false" } }
      }],
      [
        {
          Sid      = "UploadSource"
          Effect   = "Allow"
          Action   = ["s3:PutObject"]
          Resource = "${local.bucket_arn}/src/*"
        },
        {
          Sid      = "ReadArtifacts"
          Effect   = "Allow"
          Action   = ["s3:GetObject"]
          Resource = "${local.bucket_arn}/artifacts/*"
        },
        {
          Sid      = "ReadLogs"
          Effect   = "Allow"
          Action   = ["logs:GetLogEvents"]
          Resource = "${aws_cloudwatch_log_group.ci.arn}:*"
        },
        {
          # Cost Explorer has no resource-level permissions.
          Sid      = "MonthToDateCost"
          Effect   = "Allow"
          Action   = ["ce:GetCostAndUsage"]
          Resource = "*"
        },
      ],
    )
  })
}
