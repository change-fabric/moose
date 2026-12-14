terraform {
  # 1.11 for use_lockfile on the S3 backend, matching the email root.
  required_version = ">= 1.11"

  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 5.100"
    }
  }
}
