# QA mail host: one stop-when-idle t4g.micro running Maddy (deploy/qa-mail/).
# Everything is count-gated on var.qa_mail_enabled, so prod (false) plans no
# change. No MX record, no Elastic IP, no NAT gateway, no SES, and Lambda
# networking is untouched: the Lambdas reach the host over its public IPv4 name
# (local.qa_mail_host: qa-mail.<domain_name> unless qa_mail_hostname is set), which the instance upserts itself on boot.

locals {
  qa_mail_name = "${local.email_name}-qa-mail"
  qa_mail_host = var.qa_mail_hostname != "" ? var.qa_mail_hostname : "qa-mail.${var.domain_name}"
}

data "aws_ssm_parameter" "qa_mail_ami" {
  count = var.qa_mail_enabled ? 1 : 0
  name  = "/aws/service/ami-amazon-linux-latest/al2023-ami-kernel-default-arm64"
}

data "aws_vpc" "qa_mail" {
  count   = var.qa_mail_enabled ? 1 : 0
  default = true
}

# t4g.micro is not offered in every AZ (us-east-1e has none), and the default VPC
# has a subnet in each, so only subnets in an offering AZ are candidates.
data "aws_ec2_instance_type_offerings" "qa_mail" {
  count         = var.qa_mail_enabled ? 1 : 0
  location_type = "availability-zone"
  filter {
    name   = "instance-type"
    values = ["t4g.micro"]
  }
}

data "aws_subnets" "qa_mail" {
  count = var.qa_mail_enabled ? 1 : 0
  filter {
    name   = "availability-zone"
    values = data.aws_ec2_instance_type_offerings.qa_mail[0].locations
  }
  filter {
    name   = "vpc-id"
    values = [data.aws_vpc.qa_mail[0].id]
  }
  filter {
    name   = "default-for-az"
    values = ["true"]
  }
}

# A container only. The two mailbox passwords are generated on the host and put
# by `scripts/qa-mail start`, so they are never in Terraform state.
resource "aws_secretsmanager_secret" "qa_mail" {
  count                   = var.qa_mail_enabled ? 1 : 0
  name                    = "${local.email_name}/qa-mail"
  description             = "QA mail host mailbox passwords: JSON {alice, bob}. Empty until the first qa-mail-start writes it."
  recovery_window_in_days = 7
}

resource "aws_security_group" "qa_mail" {
  count       = var.qa_mail_enabled ? 1 : 0
  name        = local.qa_mail_name
  description = "QA mail host: SMTP submission and IMAPS in; HTTPS and DNS out"
  vpc_id      = data.aws_vpc.qa_mail[0].id

  ingress {
    description = "SMTP submission (STARTTLS)"
    from_port   = 587
    to_port     = 587
    protocol    = "tcp"
    cidr_blocks = ["0.0.0.0/0"]
  }
  ingress {
    description = "IMAPS"
    from_port   = 993
    to_port     = 993
    protocol    = "tcp"
    cidr_blocks = ["0.0.0.0/0"]
  }
  egress {
    description = "Package and image pulls, ACME, AWS APIs"
    from_port   = 443
    to_port     = 443
    protocol    = "tcp"
    cidr_blocks = ["0.0.0.0/0"]
  }
  egress {
    description = "DNS over UDP"
    from_port   = 53
    to_port     = 53
    protocol    = "udp"
    cidr_blocks = ["0.0.0.0/0"]
  }
  egress {
    description = "DNS over TCP"
    from_port   = 53
    to_port     = 53
    protocol    = "tcp"
    cidr_blocks = ["0.0.0.0/0"]
  }
}

resource "aws_iam_role" "qa_mail" {
  count = var.qa_mail_enabled ? 1 : 0
  name  = local.qa_mail_name
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { Service = "ec2.amazonaws.com" }
      Action    = "sts:AssumeRole"
    }]
  })
}

resource "aws_iam_role_policy_attachment" "qa_mail_ssm" {
  count      = var.qa_mail_enabled ? 1 : 0
  role       = aws_iam_role.qa_mail[0].name
  policy_arn = "arn:aws:iam::aws:policy/AmazonSSMManagedInstanceCore"
}

# The instance role is the only credential on the host. Route53 writes are
# limited to the two names the host owns; ListHostedZones is the one call AWS
# only allows on "*" and certbot-dns-route53 makes it to find the zone. The
# secret grant is Get plus Put on the single qa-mail secret. The idle stop is
# `poweroff` with shutdown behavior "stop", so no ec2 permission is granted.
resource "aws_iam_role_policy" "qa_mail" {
  count = var.qa_mail_enabled ? 1 : 0
  name  = "qa-mail"
  role  = aws_iam_role.qa_mail[0].id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Sid      = "ChangeOwnRecordsOnly"
        Effect   = "Allow"
        Action   = "route53:ChangeResourceRecordSets"
        Resource = "arn:aws:route53:::hostedzone/${var.route53_zone_id}"
        Condition = {
          "ForAllValues:StringEquals" = {
            "route53:ChangeResourceRecordSetsNormalizedRecordNames" = [local.qa_mail_host, "_acme-challenge.${local.qa_mail_host}"]
            "route53:ChangeResourceRecordSetsRecordTypes"           = ["A", "TXT"]
          }
        }
      },
      {
        Sid      = "ReadZoneRecords"
        Effect   = "Allow"
        Action   = "route53:ListResourceRecordSets"
        Resource = "arn:aws:route53:::hostedzone/${var.route53_zone_id}"
      },
      {
        Sid      = "CertbotDiscovery"
        Effect   = "Allow"
        Action   = ["route53:ListHostedZones", "route53:GetChange"]
        Resource = "*"
      },
      {
        Sid      = "OwnSecretOnly"
        Effect   = "Allow"
        Action   = ["secretsmanager:GetSecretValue", "secretsmanager:PutSecretValue"]
        Resource = aws_secretsmanager_secret.qa_mail[0].arn
      },
    ]
  })
}

resource "aws_iam_instance_profile" "qa_mail" {
  count = var.qa_mail_enabled ? 1 : 0
  name  = local.qa_mail_name
  role  = aws_iam_role.qa_mail[0].name
}

resource "aws_instance" "qa_mail" {
  count                  = var.qa_mail_enabled ? 1 : 0
  ami                    = data.aws_ssm_parameter.qa_mail_ami[0].value
  instance_type          = "t4g.micro"
  subnet_id              = sort(data.aws_subnets.qa_mail[0].ids)[0]
  vpc_security_group_ids = [aws_security_group.qa_mail[0].id]
  iam_instance_profile   = aws_iam_instance_profile.qa_mail[0].name

  associate_public_ip_address          = true
  instance_initiated_shutdown_behavior = "stop"

  # Hop limit 1 keeps containers off the instance credentials.
  metadata_options {
    http_endpoint               = "enabled"
    http_tokens                 = "required"
    http_put_response_hop_limit = 1
  }

  root_block_device {
    volume_type = "gp3"
    volume_size = 8
    encrypted   = true
  }

  user_data_base64 = base64gzip(templatefile("${path.module}/qa_mail_user_data.sh.tftpl", {
    qa_mail_host = local.qa_mail_host
    zone_id      = var.route53_zone_id
    region       = var.region
    idle_minutes = 30
    compose_yaml = file("${path.module}/../../qa-mail/compose.yaml")
    maddy_conf   = file("${path.module}/../../qa-mail/maddy.conf")
    seed_sh      = file("${path.module}/../../qa-mail/seed.sh")
  }))

  tags = { Name = local.qa_mail_name }

  # User data is first-boot only; later host changes come from the reconcile
  # step, not from replacing the instance.
  lifecycle {
    ignore_changes = [ami, user_data_base64]
    # The host's DNS and Maddy units embed the host name from first boot, and
    # ignore_changes above keeps later user data edits from touching the
    # instance. A new host name therefore replaces the instance.
    replace_triggered_by = [terraform_data.qa_mail_host]
  }
}

resource "terraform_data" "qa_mail_host" {
  count = var.qa_mail_enabled ? 1 : 0
  input = local.qa_mail_host
}
