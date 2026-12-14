variable "aws_profile" {
  description = "AWS CLI profile for the target account. Required: no account is assumed."
  type        = string
}

variable "region" {
  description = "AWS region."
  type        = string
  default     = "us-east-1"
}

variable "name" {
  description = "Name of the CodeBuild project and prefix for every other resource."
  type        = string
  default     = "moose-remote-ci"

  validation {
    condition     = can(regex("^[a-z0-9-]{3,40}$", var.name))
    error_message = "name must be 3-40 lowercase letters, digits, or dashes."
  }
}

variable "project_tag" {
  description = "Value of the Project cost allocation tag on every resource; the budget counts only this tag's spend."
  type        = string
  default     = "moose-ci"
}

variable "budget_limit_usd" {
  description = "Monthly cap in USD. At 100% of ACTUAL spend the budget action denies codebuild:StartBuild to the invoker role."
  type        = number
  default     = 20

  validation {
    condition     = var.budget_limit_usd > 0 && var.budget_limit_usd <= 100
    error_message = "budget_limit_usd must be between 0 and 100."
  }
}

variable "budget_emails" {
  description = "Addresses that get the 50, 80 and 100 percent budget notices. Required: no address is assumed."
  type        = list(string)

  validation {
    condition     = length(var.budget_emails) > 0 && length(var.budget_emails) <= 9
    error_message = "budget_emails needs 1 to 9 addresses (budgets allow 10 subscribers; the SNS topic is one)."
  }
}

variable "invoker_principal_arns" {
  description = "IAM principal ARNs (wildcards allowed) that may assume the <name>-invoker role. Required: nobody is trusted by default."
  type        = list(string)

  validation {
    condition     = length(var.invoker_principal_arns) > 0
    error_message = "invoker_principal_arns needs at least one ARN."
  }
}

variable "environment_type" {
  description = "CodeBuild environment type. ARM_CONTAINER is about 25% cheaper per minute than LINUX_CONTAINER at the same size."
  type        = string
  default     = "ARM_CONTAINER"

  validation {
    condition     = contains(["ARM_CONTAINER", "LINUX_CONTAINER"], var.environment_type)
    error_message = "environment_type must be ARM_CONTAINER or LINUX_CONTAINER."
  }
}

variable "compute_type" {
  description = "CodeBuild compute type. LARGE is 8 vCPU (16 GiB on ARM, 15 GB on x86)."
  type        = string
  default     = "BUILD_GENERAL1_LARGE"

  validation {
    condition     = contains(["BUILD_GENERAL1_MEDIUM", "BUILD_GENERAL1_LARGE", "BUILD_GENERAL1_XLARGE"], var.compute_type)
    error_message = "compute_type must be BUILD_GENERAL1_MEDIUM, BUILD_GENERAL1_LARGE or BUILD_GENERAL1_XLARGE."
  }
}

variable "image" {
  description = "CodeBuild managed image. Empty picks the Amazon Linux 2023 standard image for environment_type."
  type        = string
  default     = ""
}

variable "price_per_minute_usd" {
  description = "Override for the per-minute on-demand rate remote-ci uses for its cost estimate. Null uses local.price_per_minute (AWS Price List, us-east-1)."
  type        = number
  default     = null
}

variable "build_timeout_minutes" {
  description = "Hard stop for one build."
  type        = number
  default     = 30

  validation {
    condition     = var.build_timeout_minutes >= 5 && var.build_timeout_minutes <= 30
    error_message = "build_timeout_minutes must be 5-30."
  }
}

variable "queued_timeout_minutes" {
  description = "A build still queued after this long is dropped."
  type        = number
  default     = 5

  validation {
    condition     = var.queued_timeout_minutes >= 5 && var.queued_timeout_minutes <= 30
    error_message = "queued_timeout_minutes must be 5-30 (CodeBuild's minimum is 5)."
  }
}

variable "concurrent_build_limit" {
  description = "Most builds of the project that run at once; also the most shards remote-ci starts."
  type        = number
  default     = 2

  validation {
    condition     = var.concurrent_build_limit >= 1 && var.concurrent_build_limit <= 4
    error_message = "concurrent_build_limit must be 1-4."
  }
}
