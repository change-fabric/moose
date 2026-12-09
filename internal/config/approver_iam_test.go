package config

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// The approver reads moose-email's revocation rows directly. Its IAM grant on
// the moose-email table must stay read only and limited to WSREV# rows, and
// Terraform must pass it the table name.
func TestApproverReadsOnlyRevocationRowsFromTheEmailTable(t *testing.T) {
	raw, err := os.ReadFile("../../deploy/terraform/email/lambdas.tf")
	if err != nil {
		t.Fatal(err)
	}
	tf := string(raw)

	start := strings.Index(tf, `data "aws_iam_policy_document" "approver" {`)
	if start < 0 {
		t.Fatal("approver policy document not found")
	}
	end := strings.Index(tf[start+1:], "\ndata \"")
	if mod := strings.Index(tf[start+1:], "\nmodule \""); end < 0 || mod >= 0 && mod < end {
		end = mod
	}
	if end < 0 {
		t.Fatal("end of approver policy document not found")
	}
	policy := tf[start : start+1+end]

	stmts := regexp.MustCompile(`(?s)statement \{.*?\n  \}`).FindAllString(policy, -1)
	var emailStmts []string
	for _, s := range stmts {
		if strings.Contains(s, "aws_dynamodb_table.email") {
			emailStmts = append(emailStmts, s)
		}
	}
	if len(emailStmts) != 1 {
		t.Fatalf("want exactly one approver statement on the email table, got %d", len(emailStmts))
	}
	s := emailStmts[0]
	if !regexp.MustCompile(`actions\s*=\s*\["dynamodb:GetItem"\]`).MatchString(s) {
		t.Errorf("the email-table grant must be dynamodb:GetItem only:\n%s", s)
	}
	if !strings.Contains(s, `"dynamodb:LeadingKeys"`) || !strings.Contains(s, `["WSREV#*"]`) || !strings.Contains(s, `"ForAllValues:StringLike"`) {
		t.Errorf("the email-table grant must be limited to WSREV# leading keys:\n%s", s)
	}
	if strings.Contains(s, "/index/") {
		t.Errorf("the email-table grant must not cover its indexes:\n%s", s)
	}

	if !regexp.MustCompile(`MOOSE_APPROVER_REVOCATION_TABLE\s*=\s*aws_dynamodb_table\.email\.name`).MatchString(tf) {
		t.Error("the approver Lambda must get MOOSE_APPROVER_REVOCATION_TABLE = aws_dynamodb_table.email.name")
	}
}
