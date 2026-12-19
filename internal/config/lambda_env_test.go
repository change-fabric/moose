package config

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"testing"
)

func testPublicKeyPEM(t *testing.T) string {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&k.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
}

// These maps mirror the environment deploy/terraform/email/lambdas.tf gives each
// function. If a variable is renamed on one side only, the Lambda fails to start
// in production, so this fails first.
func TestEmailLambdaConfigAcceptsTheEnvironmentTerraformSets(t *testing.T) {
	cfg, err := Load(env(map[string]string{
		"MOOSE_CONFIG":                    "../../deploy/lambda/moose-email.yaml",
		"MOOSE_ENV":                       "prod",
		"MOOSE_DYNAMO_TABLE":              "moose-email-prod",
		"MOOSE_EMAIL_BASE_URL":            "https://moose.example.org",
		"MOOSE_EMAIL_KMS_KEY_ID":          "arn:aws:kms:us-east-1:111122223333:key/abc",
		"MOOSE_GOOGLE_OAUTH_SECRET_ARN":   "arn:aws:secretsmanager:us-east-1:111122223333:secret:g",
		"MOOSE_EMAIL_OWNER":               "owner",
		"MOOSE_EMAIL_RP_ID":               "moose.example.org",
		"MOOSE_EMAIL_RECEIPT_PUBLIC_KEY":  testPublicKeyPEM(t),
		"MOOSE_EMAIL_APPROVER_SECRET_ARN": "arn:aws:secretsmanager:us-east-1:111122223333:secret:h",
		// What lambdas.tf sets where qa_mail_enabled is false.
		"MOOSE_EMAIL_SMTPIMAP_ENABLED":       "false",
		"MOOSE_EMAIL_SMTPIMAP_ALLOWED_HOSTS": "",
		// What lambdas.tf sets where microsoft_enabled and proton_bridge_enabled are false.
		"MOOSE_EMAIL_MICROSOFT_ENABLED": "false",
		"MOOSE_EMAIL_PROTON_ENABLED":    "false",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.ValidateEmail(); err != nil {
		t.Fatal(err)
	}
	if cfg.Email.SMTPIMAPEnabled() {
		t.Fatal("the SMTP and IMAP provider must be off in prod")
	}
	if cfg.Email.MicrosoftEnabled() || cfg.Email.ProtonEnabled() {
		t.Fatal("Microsoft and Proton must be off for a tenant that configures neither")
	}
	// Live sending was turned on deliberately after the end-to-end approval
	// check; every send still needs a passkey receipt and fits the hourly cap.
	if !cfg.Email.Send.Live {
		t.Fatal("email.send.live is expected on in the shipped config")
	}
	if !cfg.Email.OAuthEnabled() {
		t.Fatal("the OAuth server must be on for the public deployment")
	}
}

// The tenant shape the owner's stacks run: microsoft_enabled = true with a
// client id, and no Proton Bridge. Both functions get the Microsoft switch from
// lambdas.tf, so both must accept it, or one fails at cold start after apply.
func TestLambdaConfigsAcceptMicrosoftOnWithoutABridge(t *testing.T) {
	shared := map[string]string{
		"MOOSE_ENV":                        "prod",
		"MOOSE_DYNAMO_TABLE":               "moose-email-prod",
		"MOOSE_EMAIL_BASE_URL":             "https://moose.example.org",
		"MOOSE_EMAIL_KMS_KEY_ID":           "arn:aws:kms:us-east-1:111122223333:key/abc",
		"MOOSE_GOOGLE_OAUTH_SECRET_ARN":    "arn:aws:secretsmanager:us-east-1:111122223333:secret:g",
		"MOOSE_MICROSOFT_OAUTH_SECRET_ARN": "arn:aws:secretsmanager:us-east-1:111122223333:secret:m",
		"MOOSE_EMAIL_OWNER":                "owner",
		"MOOSE_EMAIL_RP_ID":                "moose.example.org",
		"MOOSE_EMAIL_RECEIPT_PUBLIC_KEY":   testPublicKeyPEM(t),
		"MOOSE_EMAIL_APPROVER_SECRET_ARN":  "arn:aws:secretsmanager:us-east-1:111122223333:secret:h",
		"MOOSE_EMAIL_MICROSOFT_ENABLED":    "true",
		"MOOSE_MICROSOFT_CLIENT_ID":        "00000000-0000-0000-0000-000000000000",
	}
	with := func(extra map[string]string) map[string]string {
		m := map[string]string{}
		for k, v := range shared {
			m[k] = v
		}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}

	email, err := Load(env(with(map[string]string{
		"MOOSE_CONFIG":                       "../../deploy/lambda/moose-email.yaml",
		"MOOSE_EMAIL_SMTPIMAP_ENABLED":       "false",
		"MOOSE_EMAIL_SMTPIMAP_ALLOWED_HOSTS": "",
		"MOOSE_EMAIL_PROTON_ENABLED":         "false",
	})))
	if err != nil {
		t.Fatal(err)
	}
	if err := email.ValidateEmail(); err != nil {
		t.Fatalf("moose-email: %v", err)
	}
	if !email.Email.MicrosoftEnabled() || email.Email.ProtonEnabled() {
		t.Fatal("moose-email: want Microsoft on and Proton off")
	}

	calendar, err := Load(env(with(map[string]string{
		"MOOSE_CONFIG":               "../../deploy/lambda/moose-calendar.yaml",
		"MOOSE_EMAIL_SEND_LIVE":      "true",
		"MOOSE_CALENDAR_INVITE_LIVE": "false",
	})))
	if err != nil {
		t.Fatal(err)
	}
	if err := calendar.ValidateCalendar(); err != nil {
		t.Fatalf("moose-calendar: %v", err)
	}
	if !calendar.Email.MicrosoftEnabled() {
		t.Fatal("moose-calendar: want Microsoft on, matching moose-email")
	}
}

func TestApproverLambdaConfigAcceptsTheEnvironmentTerraformSets(t *testing.T) {
	cfg, err := Load(env(map[string]string{
		"MOOSE_CONFIG":                    "../../deploy/lambda/moose-approver.yaml",
		"MOOSE_ENV":                       "prod",
		"MOOSE_DYNAMO_TABLE":              "moose-approver-prod",
		"MOOSE_APPROVER_RP_ID":            "moose.example.org",
		"MOOSE_APPROVER_ORIGIN":           "https://moose.example.org",
		"MOOSE_APPROVER_OWNER":            "owner",
		"MOOSE_APPROVER_SIGNING_KEY_ID":   "arn:aws:kms:us-east-1:111122223333:key/sig",
		"MOOSE_APPROVER_KMS_KEY_ID":       "arn:aws:kms:us-east-1:111122223333:key/seal",
		"MOOSE_APPROVER_HMAC_SECRET_ARN":  "arn:aws:secretsmanager:us-east-1:111122223333:secret:h",
		"MOOSE_APPROVER_REVOCATION_TABLE": "moose-email-prod",
		"MOOSE_APPROVER_EMAIL_FUNCTION":   "moose-email-prod",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.ValidateApproverServe(); err != nil {
		t.Fatal(err)
	}
}
