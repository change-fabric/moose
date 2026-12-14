# scripts/remote-ci reads these with `terraform output -json`.
output "region" {
  value = var.region
}

output "project_name" {
  value = aws_codebuild_project.ci.name
}

output "bucket" {
  value = aws_s3_bucket.ci.bucket
}

output "invoker_role_arn" {
  value = aws_iam_role.invoker.arn
}

output "log_group" {
  value = aws_cloudwatch_log_group.ci.name
}

output "project_tag" {
  value = var.project_tag
}

output "concurrent_build_limit" {
  value = var.concurrent_build_limit
}

output "compute" {
  value = "${var.environment_type}/${var.compute_type}"
}

output "price_per_minute_usd" {
  description = "On-demand USD per build minute for the configured compute (see local.price_per_minute for the source)."
  value       = local.rate
}

output "budget_name" {
  value = aws_budgets_budget.ci.name
}

output "budget_action_id" {
  value = aws_budgets_budget_action.stop.action_id
}
