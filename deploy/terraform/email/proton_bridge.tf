# Proton Mail through Bridge: moose-email (a Lambda with no VPC) reaches the
# Bridge gateway on the owner's tailnet. Everything here is gated on
# proton_bridge_enabled; with it false this file adds no resource, no IAM
# statement and no environment variable, and lambdas.tf sets
# MOOSE_EMAIL_PROTON_ENABLED=false. With it true, email.proton.enabled in the
# bundled yaml decides whether Proton is on.
#
# The tailnet OAuth client lives in two SSM SecureString parameters created by
# hand, so the values never enter Terraform state. The function reads them once
# per cold start.

variable "proton_bridge_enabled" {
  description = "Lets moose-email reach the Proton Bridge gateway over the tailnet (MOOSE_EMAIL_PROTON_TAILNET and the gateway endpoints) and grants it read access to the two tailnet OAuth SSM parameters. True leaves the on or off choice to email.proton.enabled in the bundled yaml. False (the default) turns Proton off with MOOSE_EMAIL_PROTON_ENABLED, because moose-email cannot start with Proton on and no gateway."
  type        = bool
  default     = false
  validation {
    condition     = !var.proton_bridge_enabled || (var.proton_bridge_imap_host != "" && var.proton_bridge_smtp_host != "")
    error_message = "proton_bridge_enabled needs proton_bridge_imap_host and proton_bridge_smtp_host."
  }
}

variable "proton_bridge_imap_host" {
  description = "Tailnet name of the Bridge gateway for IMAP (a peer host name). Required when proton_bridge_enabled."
  type        = string
  default     = ""
}

variable "proton_bridge_imap_port" {
  description = "Gateway IMAP port."
  type        = number
  default     = 1143
}

variable "proton_bridge_imap_security" {
  description = "IMAP transport security: starttls, ssl or none."
  type        = string
  default     = "starttls"
  validation {
    condition     = contains(["starttls", "ssl", "none"], var.proton_bridge_imap_security)
    error_message = "proton_bridge_imap_security must be starttls, ssl or none."
  }
}

variable "proton_bridge_smtp_host" {
  description = "Tailnet name of the Bridge gateway for SMTP submission. Required when proton_bridge_enabled."
  type        = string
  default     = ""
}

variable "proton_bridge_smtp_port" {
  description = "Gateway SMTP submission port."
  type        = number
  default     = 1025
}

variable "proton_bridge_smtp_security" {
  description = "SMTP transport security: starttls, ssl or none."
  type        = string
  default     = "starttls"
  validation {
    condition     = contains(["starttls", "ssl", "none"], var.proton_bridge_smtp_security)
    error_message = "proton_bridge_smtp_security must be starttls, ssl or none."
  }
}

variable "proton_bridge_ssm_id_parameter" {
  description = "SSM SecureString parameter holding the tailnet OAuth client id (put by hand; Terraform never sees the value)."
  type        = string
  default     = "/moose/tailscale/TAILSCALE_LAMBDA_OAUTH_CLIENT_ID"
}

variable "proton_bridge_ssm_secret_parameter" {
  description = "SSM SecureString parameter holding the tailnet OAuth client secret."
  type        = string
  default     = "/moose/tailscale/TAILSCALE_LAMBDA_OAUTH_CLIENT_SECRET"
}

variable "proton_bridge_ssm_kms_key_arn" {
  description = "Customer managed KMS key that encrypts the two parameters. Empty means the AWS managed aws/ssm key, which needs no extra permission."
  type        = string
  default     = ""
}

locals {
  proton_bridge_param_arns = [
    for p in [var.proton_bridge_ssm_id_parameter, var.proton_bridge_ssm_secret_parameter] :
    "arn:aws:ssm:${var.region}:${data.aws_caller_identity.current.account_id}:parameter${p}"
  ]

  # Merged into the moose-email environment; empty when disabled.
  proton_bridge_env = var.proton_bridge_enabled ? {
    MOOSE_EMAIL_PROTON_TAILNET              = "true"
    MOOSE_EMAIL_PROTON_TAILNET_ID_PARAM     = var.proton_bridge_ssm_id_parameter
    MOOSE_EMAIL_PROTON_TAILNET_SECRET_PARAM = var.proton_bridge_ssm_secret_parameter
    MOOSE_EMAIL_PROTON_IMAP_HOST            = var.proton_bridge_imap_host
    MOOSE_EMAIL_PROTON_IMAP_PORT            = tostring(var.proton_bridge_imap_port)
    MOOSE_EMAIL_PROTON_IMAP_SECURITY        = var.proton_bridge_imap_security
    MOOSE_EMAIL_PROTON_SMTP_HOST            = var.proton_bridge_smtp_host
    MOOSE_EMAIL_PROTON_SMTP_PORT            = tostring(var.proton_bridge_smtp_port)
    MOOSE_EMAIL_PROTON_SMTP_SECURITY        = var.proton_bridge_smtp_security
  } : {}
}

# The IAM statements are dynamic blocks in data.aws_iam_policy_document.email
# (lambdas.tf), driven by proton_bridge_enabled and the KMS key variable.
