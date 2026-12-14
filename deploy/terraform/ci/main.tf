# On-demand remote CI: a CodeBuild project that runs one allow-listed make
# target (deploy/ci/buildspec.yml) against a source zip that scripts/remote-ci
# uploads. Nothing here runs while no build does: no VPC, no NAT, no instance.

data "aws_caller_identity" "current" {}

locals {
  account_id = data.aws_caller_identity.current.account_id

  # On-demand rates in USD per build minute, us-east-1, from the AWS Price List
  # API (offers/v1.0/aws/CodeBuild/current/us-east-1/index.json, usage types
  # USE1-Build-Min:ARM:g1.* and USE1-Build-Min:Linux:g1.*), read 2026-12-14.
  price_per_minute = {
    "ARM_CONTAINER/BUILD_GENERAL1_MEDIUM"   = 0.007
    "ARM_CONTAINER/BUILD_GENERAL1_LARGE"    = 0.015
    "ARM_CONTAINER/BUILD_GENERAL1_XLARGE"   = 0.06
    "LINUX_CONTAINER/BUILD_GENERAL1_MEDIUM" = 0.01
    "LINUX_CONTAINER/BUILD_GENERAL1_LARGE"  = 0.02
    "LINUX_CONTAINER/BUILD_GENERAL1_XLARGE" = 0.0798
  }
  rate = coalesce(var.price_per_minute_usd, local.price_per_minute["${var.environment_type}/${var.compute_type}"])

  default_image = {
    ARM_CONTAINER   = "aws/codebuild/amazonlinux-aarch64-standard:3.0"
    LINUX_CONTAINER = "aws/codebuild/amazonlinux-x86_64-standard:5.0"
  }
  image = var.image != "" ? var.image : local.default_image[var.environment_type]

  bucket         = "${var.name}-${local.account_id}"
  bucket_arn     = "arn:aws:s3:::${local.bucket}"
  log_group_name = "/aws/codebuild/${var.name}"
}

resource "aws_s3_bucket" "ci" {
  bucket        = local.bucket
  force_destroy = true # only one-day source zips and seven-day artifacts live here
}

resource "aws_s3_bucket_public_access_block" "ci" {
  bucket                  = aws_s3_bucket.ci.id
  block_public_acls       = true
  block_public_policy     = true
  ignore_public_acls      = true
  restrict_public_buckets = true
}

resource "aws_s3_bucket_ownership_controls" "ci" {
  bucket = aws_s3_bucket.ci.id
  rule {
    object_ownership = "BucketOwnerEnforced"
  }
}

resource "aws_s3_bucket_server_side_encryption_configuration" "ci" {
  bucket = aws_s3_bucket.ci.id
  rule {
    apply_server_side_encryption_by_default {
      sse_algorithm = "AES256"
    }
  }
}

resource "aws_s3_bucket_lifecycle_configuration" "ci" {
  bucket = aws_s3_bucket.ci.id

  rule {
    id     = "source-1d"
    status = "Enabled"
    filter {
      prefix = "src/"
    }
    expiration {
      days = 1
    }
    abort_incomplete_multipart_upload {
      days_after_initiation = 1
    }
  }

  rule {
    id     = "artifacts-7d"
    status = "Enabled"
    filter {
      prefix = "artifacts/"
    }
    expiration {
      days = 7
    }
    abort_incomplete_multipart_upload {
      days_after_initiation = 1
    }
  }
}

resource "aws_s3_bucket_policy" "ci" {
  bucket = aws_s3_bucket.ci.id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Sid       = "TlsOnly"
      Effect    = "Deny"
      Principal = "*"
      Action    = "s3:*"
      Resource  = [local.bucket_arn, "${local.bucket_arn}/*"]
      Condition = { Bool = { "aws:SecureTransport" = "false" } }
    }]
  })
  depends_on = [aws_s3_bucket_public_access_block.ci]
}

resource "aws_cloudwatch_log_group" "ci" {
  name              = local.log_group_name
  retention_in_days = 14
}

resource "aws_codebuild_project" "ci" {
  name                   = var.name
  description            = "moose remote CI: one allow-listed make target per build (scripts/remote-ci)"
  service_role           = aws_iam_role.build.arn
  build_timeout          = var.build_timeout_minutes
  queued_timeout         = var.queued_timeout_minutes
  concurrent_build_limit = var.concurrent_build_limit

  # remote-ci overrides the location per run (a unique key under src/); the
  # invoker policy refuses any location outside that prefix.
  source {
    type      = "S3"
    location  = "${local.bucket}/src/none.zip"
    buildspec = "deploy/ci/buildspec.yml"
  }

  artifacts {
    type           = "S3"
    location       = local.bucket
    path           = "artifacts"
    namespace_type = "BUILD_ID"
    packaging      = "ZIP"
    name           = "out.zip"
  }

  environment {
    type         = var.environment_type
    compute_type = var.compute_type
    image        = local.image
    # scripts/go, scripts/node and scripts/playwright run docker.
    privileged_mode             = true
    image_pull_credentials_type = "CODEBUILD"
  }

  # Free, best effort: reused only when the next build lands on the same host.
  cache {
    type  = "LOCAL"
    modes = ["LOCAL_DOCKER_LAYER_CACHE", "LOCAL_SOURCE_CACHE"]
  }

  logs_config {
    cloudwatch_logs {
      status     = "ENABLED"
      group_name = aws_cloudwatch_log_group.ci.name
    }
    s3_logs {
      status = "DISABLED"
    }
  }
}
