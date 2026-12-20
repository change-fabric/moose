# Plan-level checks for external_dns: a tenant whose DNS is outside Route53 gets
# no aws_route53_record and two outputs to copy, and a Route53 tenant keeps the
# same record addresses. No AWS calls: the provider is mocked.
mock_provider "aws" {
  mock_data "aws_caller_identity" {
    defaults = { account_id = "123456789012" }
  }
  mock_data "aws_iam_policy_document" {
    defaults = { json = "{\"Version\":\"2012-10-17\",\"Statement\":[]}" }
  }
}

# The real provider knows these at plan time (the record names come later); the
# mock does not, and for_each needs them.
override_resource {
  target          = aws_acm_certificate.this
  override_during = plan
  values = {
    arn = "arn:aws:acm:us-east-1:123456789012:certificate/00000000-0000-0000-0000-000000000000"
    domain_validation_options = [{
      domain_name           = "moose.example.com"
      resource_record_name  = "_token.moose.example.com."
      resource_record_type  = "CNAME"
      resource_record_value = "_value.acm-validations.aws."
    }]
  }
}

override_resource {
  target          = aws_apigatewayv2_domain_name.this
  override_during = plan
  values = {
    domain_name_configuration = {
      target_domain_name = "d-example.execute-api.us-east-1.amazonaws.com"
      hosted_zone_id     = "ZAPI"
    }
  }
}

variables {
  aws_profile          = "test"
  env                  = "qa"
  domain_name          = "moose.example.com"
  owner                = "test"
  github_repository_id = "1"
  budget_emails        = ["a@example.com"]
}

run "external_dns_writes_no_record" {
  command = plan
  variables { external_dns = true }
  plan_options {
    target = [aws_route53_record.validation, aws_route53_record.alias, aws_apigatewayv2_domain_name.this]
  }

  assert {
    condition     = length(aws_route53_record.validation) == 0 && length(aws_route53_record.alias) == 0
    error_message = "external_dns=true must plan no aws_route53_record"
  }
  assert {
    condition     = aws_acm_certificate_validation.this.validation_record_fqdns == null
    error_message = "external_dns=true must wait for the certificate without naming a record"
  }
  assert {
    condition     = output.external_dns_validation_records == [{ name = "_token.moose.example.com.", type = "CNAME", value = "_value.acm-validations.aws." }]
    error_message = "external_dns_validation_records must give the certificate's record"
  }
  assert {
    condition     = output.external_dns_host_record.name == "moose.example.com" && output.external_dns_host_record.type == "CNAME" && output.external_dns_host_record.value == "d-example.execute-api.us-east-1.amazonaws.com"
    error_message = "external_dns_host_record must point domain_name at the API's regional name"
  }
}

# The first of the two applies creates the certificate alone, and its output must
# already be there to copy.
run "certificate_alone_gives_the_validation_record" {
  command = plan
  variables { external_dns = true }
  plan_options {
    target = [aws_acm_certificate.this]
  }

  assert {
    condition     = length(output.external_dns_validation_records) == 1
    error_message = "a plan of the certificate alone must give external_dns_validation_records"
  }
}

run "route53_stays_the_default" {
  command = plan
  variables { route53_zone_id = "ZTEST" }
  plan_options {
    target = [aws_route53_record.validation, aws_route53_record.alias, aws_apigatewayv2_domain_name.this]
  }

  assert {
    condition     = toset(keys(aws_route53_record.alias)) == toset(["A", "AAAA"]) && keys(aws_route53_record.validation) == ["moose.example.com"]
    error_message = "a Route53 tenant keeps the two aliases and the validation record at the same addresses"
  }
  assert {
    condition     = output.external_dns_validation_records == null && output.external_dns_host_record == null
    error_message = "a Route53 tenant gets no external DNS output"
  }
  assert {
    condition     = aws_acm_certificate_validation.this.validation_record_fqdns != null
    error_message = "a Route53 tenant names its validation record, or every apply replaces the validation"
  }
}

run "zone_id_is_required_without_external_dns" {
  command = plan
  plan_options {
    target = [aws_route53_record.alias]
  }
  expect_failures = [var.route53_zone_id]
}

run "zone_id_is_refused_with_external_dns" {
  command = plan
  variables {
    external_dns    = true
    route53_zone_id = "ZTEST"
  }
  plan_options {
    target = [aws_route53_record.alias]
  }
  expect_failures = [var.route53_zone_id]
}

run "qa_mail_is_refused_with_external_dns" {
  command = plan
  variables {
    external_dns    = true
    qa_mail_enabled = true
  }
  plan_options {
    target = [aws_iam_role.qa_mail]
  }
  expect_failures = [var.qa_mail_enabled]
}
