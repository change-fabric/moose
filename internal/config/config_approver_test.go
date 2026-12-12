package config

import (
	"strings"
	"testing"
	"time"
)

const approverBase = "approver: {rp_id: moose.example.org, origin: 'https://moose.example.org', owner: owner%s}\n"

var hmacSecret = strings.Repeat("h", 40)

func TestApproverServeDevSettings(t *testing.T) {
	cfg := load(t, strings.Replace(approverBase, "%s", "", 1), map[string]string{
		"MOOSE_APPROVER_DEV_KEY": devKey, "MOOSE_APPROVER_HMAC_SECRET": hmacSecret,
	})
	if err := cfg.ValidateApproverServe(); err != nil {
		t.Fatal(err)
	}
	if cfg.Approver.DevKey != devKey || cfg.Approver.HMACSecret != hmacSecret {
		t.Fatalf("env settings not applied: %+v", cfg.Approver)
	}
}

func TestApproverServeRequirements(t *testing.T) {
	good := map[string]string{"MOOSE_APPROVER_DEV_KEY": devKey, "MOOSE_APPROVER_HMAC_SECRET": hmacSecret}
	with := func(over map[string]string) map[string]string {
		m := map[string]string{}
		for k, v := range good {
			m[k] = v
		}
		for k, v := range over {
			if v == "" {
				delete(m, k)
			} else {
				m[k] = v
			}
		}
		return m
	}
	cases := []struct {
		name, section string
		env           map[string]string
		want          string
	}{
		{"no owner", "approver: {rp_id: x, origin: 'https://x'}\n", good, "approver.owner"},
		{"origin with a path", "approver: {rp_id: x, origin: 'https://x/approve', owner: owner}\n", good, "no path"},
		{"no preview key", strings.Replace(approverBase, "%s", "", 1), with(map[string]string{"MOOSE_APPROVER_DEV_KEY": ""}), "approver.kms_key_id"},
		{"both preview keys", strings.Replace(approverBase, "%s", ", kms_key_id: k", 1), good, "not both"},
		{"short dev key", strings.Replace(approverBase, "%s", "", 1), with(map[string]string{"MOOSE_APPROVER_DEV_KEY": "c2hvcnQ="}), "32 bytes"},
		{"no secret", strings.Replace(approverBase, "%s", "", 1), with(map[string]string{"MOOSE_APPROVER_HMAC_SECRET": ""}), "MOOSE_APPROVER_HMAC_SECRET_ARN"},
		{"short secret", strings.Replace(approverBase, "%s", "", 1), with(map[string]string{"MOOSE_APPROVER_HMAC_SECRET": "short"}), "at least 32"},
		{"secret and arn", strings.Replace(approverBase, "%s", "", 1), with(map[string]string{"MOOSE_APPROVER_HMAC_SECRET_ARN": "arn:x"}), "not both"},
		{"two signing keys", strings.Replace(approverBase, "%s", ", signing_key_id: k", 1), with(map[string]string{"MOOSE_APPROVER_DEV_SIGNING_KEY": "pem"}), "signing_key_id"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wantErr(t, load(t, tc.section, tc.env).ValidateApproverServe(), tc.want)
		})
	}
}

func TestApproverServeProdRefusesDevSettings(t *testing.T) {
	prodSection := "env: prod\n" + strings.Replace(approverBase, "%s", ", kms_key_id: k, signing_key_id: s", 1)
	ok := load(t, prodSection, map[string]string{"MOOSE_APPROVER_HMAC_SECRET_ARN": "arn:x", "MOOSE_APPROVER_REVOCATION_TABLE": "moose-email-prod"})
	if err := ok.ValidateApproverServe(); err != nil {
		t.Fatalf("a complete prod config: %v", err)
	}
	if ok.Approver.RevocationTable != "moose-email-prod" {
		t.Fatalf("MOOSE_APPROVER_REVOCATION_TABLE not applied: %q", ok.Approver.RevocationTable)
	}
	// Prod must read revocation rows directly, never only over the HTTPS hop.
	wantErr(t, load(t, prodSection, map[string]string{"MOOSE_APPROVER_HMAC_SECRET_ARN": "arn:x"}).ValidateApproverServe(), "MOOSE_APPROVER_REVOCATION_TABLE is required")
	wantErr(t, load(t, "env: prod\n"+strings.Replace(approverBase, "%s", ", kms_key_id: k", 1), map[string]string{"MOOSE_APPROVER_HMAC_SECRET_ARN": "arn:x"}).ValidateApproverServe(), "signing_key_id is required")
	wantErr(t, load(t, "env: prod\n"+strings.Replace(approverBase, "%s", ", signing_key_id: s", 1), map[string]string{"MOOSE_APPROVER_DEV_KEY": devKey, "MOOSE_APPROVER_HMAC_SECRET_ARN": "arn:x"}).ValidateApproverServe(), "refuses")
	wantErr(t, load(t, prodSection, map[string]string{"MOOSE_APPROVER_HMAC_SECRET": hmacSecret}).ValidateApproverServe(), "refuses")
}

func TestApproverSettingsComeFromTheEnvironment(t *testing.T) {
	cfg := load(t, "approver: {}\n", map[string]string{
		"MOOSE_APPROVER_RP_ID": "moose.example.org", "MOOSE_APPROVER_ORIGIN": "https://moose.example.org", "MOOSE_APPROVER_OWNER": "owner",
		"MOOSE_APPROVER_SIGNING_KEY_ID": "alias/receipts", "MOOSE_APPROVER_KMS_KEY_ID": "alias/seal", "MOOSE_APPROVER_HMAC_SECRET_ARN": "arn:x",
	})
	a := cfg.Approver
	if a.RPID != "moose.example.org" || a.Origin != "https://moose.example.org" || a.Owner != "owner" ||
		a.SigningKeyID != "alias/receipts" || a.KMSKeyID != "alias/seal" || a.HMACSecretARN != "arn:x" {
		t.Fatalf("env overrides not applied: %+v", a)
	}
}

func TestHistoryRetentionDefaults(t *testing.T) {
	cfg := load(t, strings.Replace(approverBase, "%s", "", 1), nil)
	if err := cfg.ValidateApprover(); err != nil {
		t.Fatal(err)
	}
	h := cfg.Approver.History
	if got := h.ContentRetention(); got != 90*24*time.Hour {
		t.Errorf("default content retention = %v, want 90 days", got)
	}
	if got := h.MetadataRetention(); got != 365*24*time.Hour {
		t.Errorf("default metadata retention = %v, want 365 days", got)
	}
	set := load(t, strings.Replace(approverBase, "%s", ", history: {content_days: 30, metadata_days: 200}", 1), nil)
	if err := set.ValidateApprover(); err != nil {
		t.Fatal(err)
	}
	if got := set.Approver.History.ContentRetention(); got != 30*24*time.Hour {
		t.Errorf("content retention = %v, want 30 days", got)
	}
	if got := set.Approver.History.MetadataRetention(); got != 200*24*time.Hour {
		t.Errorf("metadata retention = %v, want 200 days", got)
	}
}

func TestHistoryRetentionBounds(t *testing.T) {
	for name, tc := range map[string]struct{ history, want string }{
		"content below the floor":               {"{content_days: -1}", "content_days"},
		"content above the ceiling":             {"{content_days: 366, metadata_days: 400}", "content_days"},
		"metadata below content":                {"{content_days: 90, metadata_days: 30}", "metadata_days"},
		"metadata above the ceiling":            {"{metadata_days: 731}", "metadata_days"},
		"default metadata below a long content": {"{content_days: 400}", "content_days"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := load(t, strings.Replace(approverBase, "%s", ", history: "+tc.history, 1), nil)
			wantErr(t, cfg.ValidateApprover(), tc.want)
		})
	}
	for name, h := range map[string]string{"ceilings": "{content_days: 365, metadata_days: 730}", "floor": "{content_days: 1, metadata_days: 1}"} {
		cfg := load(t, strings.Replace(approverBase, "%s", ", history: "+h, 1), nil)
		if err := cfg.ValidateApprover(); err != nil {
			t.Fatalf("the %s themselves are valid: %v", name, err)
		}
	}
}
