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

// scripts/approver-enroll.sh runs the approver outside Lambda with the
// approver_env output, and the enroll command validates the config first. The
// output must carry every variable the Lambda gets (MOOSE_CONFIG aside), which
// TestApproverLambdaConfigAcceptsTheEnvironmentTerraformSets validates.
func TestApproverEnvOutputCoversTheLambdaEnvironment(t *testing.T) {
	block := func(path, opener string) map[string]bool {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		tf := string(raw)
		start := strings.Index(tf, opener)
		if start < 0 {
			t.Fatalf("%s: %q not found", path, opener)
		}
		end := strings.Index(tf[start:], "\n  }")
		if end < 0 {
			t.Fatalf("%s: end of %q not found", path, opener)
		}
		keys := map[string]bool{}
		for _, m := range regexp.MustCompile(`(?m)^\s+(MOOSE_[A-Z0-9_]+)\s*=`).FindAllStringSubmatch(tf[start:start+end], -1) {
			keys[m[1]] = true
		}
		return keys
	}
	lambda := block("../../deploy/terraform/email/lambdas.tf", "module \"approver\" {\n  source = \"../modules/lambda-service\"\n\n  name              = local.approver_name")
	out := block("../../deploy/terraform/email/outputs.tf", `output "approver_env" {`)
	if len(lambda) < 5 {
		t.Fatalf("parsed only %d Lambda env keys: %v", len(lambda), lambda)
	}
	for k := range lambda {
		if k != "MOOSE_CONFIG" && !out[k] {
			t.Errorf("approver_env lacks %s, which the approver Lambda gets", k)
		}
	}
}
