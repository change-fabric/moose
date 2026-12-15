variable "aws_profile" {
  description = "AWS CLI profile for the target account. Required: no account is assumed."
  type        = string
}

variable "region" {
  description = "AWS region."
  type        = string
  default     = "us-east-1"
}

variable "env" {
  description = "Deployment environment name, used in resource names (moose-email-<env>)."
  type        = string
  default     = "dev"

  validation {
    condition     = can(regex("^[a-z0-9-]{1,16}$", var.env))
    error_message = "env must be 1-16 lowercase letters, digits, or dashes."
  }
}

variable "domain_name" {
  description = "Public hostname for /email/mcp and /approve, in a Route53 zone you control unless external_dns is true (for example moose.example.com for production and moose.staging.example.com for a staging or QA stack; any hostname works). Required: there is no default, so no deployment is tied to someone else's domain."
  type        = string
}

variable "external_dns" {
  description = "True when domain_name's DNS is hosted outside Route53. No DNS record is written: add the records in the external_dns_validation_records and external_dns_host_record outputs at the DNS host by hand."
  type        = bool
  default     = false
}

variable "route53_zone_id" {
  description = "Existing Route53 hosted zone id for domain_name. Required unless external_dns is true, and then left empty. The zone is never managed here; only aws_route53_record resources are."
  type        = string
  default     = ""

  validation {
    condition     = var.external_dns ? var.route53_zone_id == "" : var.route53_zone_id != ""
    error_message = "Set route53_zone_id, or set external_dns = true and leave route53_zone_id empty."
  }
}

variable "owner" {
  description = "Tenant owner id. moose-email issues tokens to it and moose-approver accepts approvals only from its passkeys. One owner per deployment."
  type        = string

  validation {
    condition     = can(regex("^[a-z0-9][a-z0-9-]{0,31}$", var.owner))
    error_message = "owner must be 1-32 lowercase letters, digits, or dashes."
  }
}

variable "email_zip_path" {
  description = "moose-email deployment zip. Build it with `make lambda-email`."
  type        = string
  default     = "../../../dist/moose-email.zip"
}

variable "calendar_zip_path" {
  description = "moose-calendar deployment zip. Build it with `make lambda-calendar`."
  type        = string
  default     = "../../../dist/moose-calendar.zip"
}

variable "approver_zip_path" {
  description = "moose-approver deployment zip. Build it with `make lambda-approver`."
  type        = string
  default     = "../../../dist/moose-approver.zip"
}

variable "sweeper_zip_path" {
  description = "moose-attach-sweeper deployment zip. Build it with `make lambda-sweeper`."
  type        = string
  default     = "../../../dist/moose-attach-sweeper.zip"
}

variable "alarm_emails" {
  description = "Addresses subscribed to the moose alerts topic (function, API, table and attachment sweeper alarms). Null means the same addresses as budget_emails. Each must confirm the SNS subscription once."
  type        = list(string)
  default     = null
}

variable "github_repository_id" {
  description = "Immutable numeric id of the GitHub repository whose Actions may assume the deploy role (gh api repos/<owner>/<repo> --jq .id). The id survives renames; the name does not."
  type        = string

  validation {
    condition     = can(regex("^[0-9]+$", var.github_repository_id))
    error_message = "github_repository_id must be the numeric repository id."
  }
}

variable "budget_limit_usd" {
  description = "Monthly cost budget for resources tagged Project=moose, in USD."
  type        = number
  default     = 25
}

variable "budget_emails" {
  description = "Addresses notified when the budget reaches 80 percent (actual) or 100 percent (forecast)."
  type        = list(string)

  validation {
    condition     = length(var.budget_emails) > 0
    error_message = "budget_emails needs at least one address."
  }
}

variable "deletion_protection" {
  description = "Protect the DynamoDB tables from deletion. Turn off only to tear a tenant down."
  type        = bool
  default     = true
}

variable "api_throttle_rate" {
  description = "Steady-state requests per second the API accepts. The Lambda concurrency quota is shared across the account, so this also bounds how much of it moose can use."
  type        = number
  default     = 20
}

variable "api_throttle_burst" {
  description = "Burst requests the API accepts."
  type        = number
  default     = 40
}

variable "microsoft_client_id" {
  description = "Application (client) id of the Microsoft Entra app registration. Not a secret. Empty until the app is registered; it is passed to moose-email and moose-calendar as MOOSE_MICROSOFT_CLIENT_ID."
  type        = string
  default     = ""

  validation {
    condition     = var.microsoft_client_id == "" || can(regex("^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$", var.microsoft_client_id))
    error_message = "microsoft_client_id must be empty or the app registration's GUID."
  }
}

variable "microsoft_client_secret_expires_on" {
  description = "Date the Microsoft client secret expires (YYYY-MM-DD; Entra allows 24 months at most). A one-off reminder goes to the alerts topic 30 days before. Null means no secret yet and no reminder."
  type        = string
  default     = null

  validation {
    condition     = var.microsoft_client_secret_expires_on == null || can(regex("^[0-9]{4}-[0-9]{2}-[0-9]{2}$", coalesce(var.microsoft_client_secret_expires_on, "x")))
    error_message = "microsoft_client_secret_expires_on must be YYYY-MM-DD or null."
  }
}

variable "microsoft_enabled" {
  description = "Turns Microsoft on for this tenant: sets MOOSE_EMAIL_MICROSOFT_ENABLED on the email and calendar functions, which overrides email.microsoft.enabled in the bundled yaml. True needs microsoft_client_id (the plan refuses it without one) and a stored client secret, or neither function starts. It also schedules moose-email's staged-send sweep every 15 minutes and adds its alarms. False (the default) keeps Microsoft off and schedules nothing."
  type        = bool
  default     = false

  validation {
    condition     = !var.microsoft_enabled || var.microsoft_client_id != ""
    error_message = "microsoft_enabled = true needs microsoft_client_id, or moose-email does not start."
  }
}

variable "github_oidc_enabled" {
  description = "Create the GitHub Actions deploy role (and read the account's GitHub OIDC provider). Turn off for a tenant that does not deploy from GitHub Actions."
  type        = bool
  default     = true
}

variable "github_oidc_sub" {
  description = "The token.actions.githubusercontent.com:sub claim allowed to assume the deploy role."
  type        = string
  default     = "repo:change-fabric/moose:ref:refs/heads/main"
}

variable "email_send_live" {
  description = "Value of MOOSE_EMAIL_SEND_LIVE on the email and calendar functions; overrides email.send.live in the bundled yaml. Prod sets true (its yaml is true)."
  type        = bool
  default     = false
}

variable "calendar_invite_live" {
  description = "Value of MOOSE_CALENDAR_INVITE_LIVE on the email and calendar functions; overrides calendar.invite.live in the bundled yaml."
  type        = bool
  default     = false
}

variable "qa_mail_enabled" {
  description = "Turns on the SMTP and IMAP provider on the email function (MOOSE_EMAIL_SMTPIMAP_ENABLED) and allows it to connect only to the QA mail host name (qa_mail_hostname). Also creates the QA mail host (qa_mail.tf), which writes its own Route53 records, so it cannot be used with external_dns."
  type        = bool
  default     = false

  validation {
    condition     = !(var.qa_mail_enabled && var.external_dns)
    error_message = "qa_mail_enabled needs a Route53 zone, so it must be false when external_dns is true."
  }
}

variable "qa_mail_hostname" {
  description = "Optional hostname for the QA mail host, in the same Route53 zone as domain_name. Empty means qa-mail.<domain_name>. Set it when you want a name that does not follow that pattern (for example mailtest.example.com)."
  type        = string
  default     = ""
  validation {
    condition     = var.qa_mail_hostname == "" || can(regex("^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\\.)+[a-z]{2,}$", var.qa_mail_hostname))
    error_message = "qa_mail_hostname must be empty or a lowercase DNS name such as mailtest.example.com."
  }
}
