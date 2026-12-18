output "account_id" {
  description = "AWS account the root is applied into."
  value       = data.aws_caller_identity.current.account_id
}

output "mcp_url" {
  description = "Connector URL for Claude.ai and Claude Code."
  value       = "${local.origin}/email/mcp"
}

output "calendar_mcp_url" {
  description = "Connector URL for the calendar MCP server (a second connector in Claude, with its own login)."
  value       = "${local.origin}/calendar/mcp"
}

output "calendar_function_name" {
  value = module.calendar.function_name
}

output "external_dns_validation_records" {
  description = "Certificate validation records to add at the DNS host and keep, since ACM renews through them (null unless external_dns)."
  value = var.external_dns ? [
    for o in aws_acm_certificate.this.domain_validation_options : {
      name  = o.resource_record_name
      type  = o.resource_record_type
      value = o.resource_record_value
    }
  ] : null
}

output "external_dns_host_record" {
  description = "Record that points domain_name at the API, to add at the DNS host (null unless external_dns)."
  value = var.external_dns ? {
    name  = var.domain_name
    type  = "CNAME"
    value = aws_apigatewayv2_domain_name.this.domain_name_configuration[0].target_domain_name
  } : null
}

output "google_redirect_uri" {
  description = "Authorized redirect URI to register on the tenant's Google OAuth client."
  value       = "${local.origin}/connect/google/callback"
}

output "microsoft_redirect_uri" {
  description = "Redirect URI to register on the tenant's Microsoft Entra app registration (Web platform)."
  value       = "${local.origin}/connect/microsoft/callback"
}

output "connect_url" {
  description = "Start here to sign in and connect Google accounts."
  value       = "${local.origin}/connect/login"
}

output "google_oauth_secret_arn" {
  description = "Secrets Manager secret that holds the Google OAuth client as JSON {client_id, client_secret}. Terraform never writes its value."
  value       = aws_secretsmanager_secret.google_oauth.arn
}

output "google_oauth_secret_put" {
  description = "Command that stores the Google OAuth client without it passing through Terraform. Fill in the two values."
  value       = "aws secretsmanager put-secret-value --profile ${var.aws_profile} --region ${var.region} --secret-id ${aws_secretsmanager_secret.google_oauth.arn} --secret-string '{\"client_id\":\"<id>\",\"client_secret\":\"<secret>\"}'"
}

output "microsoft_oauth_secret_arn" {
  description = "Secrets Manager secret that holds the Microsoft Entra client secret as JSON {client_secret}. Terraform never writes its value."
  value       = aws_secretsmanager_secret.microsoft_oauth.arn
}

output "microsoft_oauth_secret_put" {
  description = "Command that stores the Microsoft client secret without it passing through Terraform. Fill in the value."
  value       = "aws secretsmanager put-secret-value --profile ${var.aws_profile} --region ${var.region} --secret-id ${aws_secretsmanager_secret.microsoft_oauth.arn} --secret-string '{\"client_secret\":\"<secret>\"}'"
}

output "email_function_name" {
  value = module.email.function_name
}

output "approver_function_name" {
  value = module.approver.function_name
}

output "deploy_role_arn" {
  description = "Role GitHub Actions assumes to update function code."
  value       = one(aws_iam_role.deploy[*].arn)
}

output "receipt_public_key_pem" {
  description = "Public half of the receipt signing key, pinned into moose-email."
  value       = data.aws_kms_public_key.receipt.public_key_pem
}

# Environment for `moose-approver enroll`, which runs from your machine (see
# scripts/approver-enroll.sh) and prints the one-time passkey enrollment link.
output "approver_env" {
  description = "Environment moose-approver needs outside Lambda, for the enroll command."
  value = {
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

output "attachments_bucket" {
  description = "Private bucket email_get_attachment streams into (objects live about an hour)."
  value       = aws_s3_bucket.attachments.bucket
}

output "sweeper_function_name" {
  value = module.sweeper.function_name
}

output "env" {
  description = "Environment name of this deployment."
  value       = var.env
}

output "qa_mail_instance_id" {
  description = "Instance id of the QA mail host (null unless qa_mail_enabled)."
  value       = one(aws_instance.qa_mail[*].id)
}

output "qa_mail_hostname" {
  description = "Name the QA mail host publishes on boot (null unless qa_mail_enabled)."
  value       = var.qa_mail_enabled ? local.qa_mail_host : null
}

output "qa_mail_secret_arn" {
  description = "Container for the QA mailbox passwords (null unless qa_mail_enabled)."
  value       = one(aws_secretsmanager_secret.qa_mail[*].arn)
}
