# Both tables share the shape internal/accounts/store/dynamo expects: pk/sk, a
# sparse g1-index on the lowercased address, and a ttl attribute. The ttl
# attribute covers every row family, including the approver's history rows
# (HIST#), owner queue (OWNQ#) and version counter (VER#), and the email table's
# outcome outbox (OUTBOX#); none of them needs a new table or index.
resource "aws_dynamodb_table" "email" {
  name                        = local.email_name
  billing_mode                = "PAY_PER_REQUEST"
  hash_key                    = "pk"
  range_key                   = "sk"
  deletion_protection_enabled = var.deletion_protection

  attribute {
    name = "pk"
    type = "S"
  }

  attribute {
    name = "sk"
    type = "S"
  }

  attribute {
    name = "g1"
    type = "S"
  }

  global_secondary_index {
    name            = "g1-index"
    hash_key        = "g1"
    projection_type = "ALL"
  }

  ttl {
    attribute_name = "ttl"
    enabled        = true
  }

  # Accounts and the send ledger live here: keep a recovery window.
  point_in_time_recovery {
    enabled = true
  }
}

resource "aws_dynamodb_table" "approver" {
  name                        = local.approver_name
  billing_mode                = "PAY_PER_REQUEST"
  hash_key                    = "pk"
  range_key                   = "sk"
  deletion_protection_enabled = var.deletion_protection

  attribute {
    name = "pk"
    type = "S"
  }

  attribute {
    name = "sk"
    type = "S"
  }

  attribute {
    name = "g1"
    type = "S"
  }

  global_secondary_index {
    name            = "g1-index"
    hash_key        = "g1"
    projection_type = "ALL"
  }

  ttl {
    attribute_name = "ttl"
    enabled        = true
  }

  # Passkeys, requests, receipts and the approval history. Approval content
  # (body, recipients, calendar fields) is kept only KMS-sealed, for
  # approver.history.content_days (default 90), and decision metadata for
  # metadata_days (default 365); the ttl attribute above deletes both. PITR
  # stays off on purpose (D1, A12): a point-in-time copy would keep sealed
  # content past its retention, so deletion is real within the DynamoDB TTL lag
  # (up to 48 hours) and readers check expiry. Do not turn this on without
  # amending PRINCIPLES.md "No stored mail content".
  point_in_time_recovery {
    enabled = false
  }
}
