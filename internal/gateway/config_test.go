package gateway

import (
	"errors"
	"strings"
	"testing"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func noFile(string) ([]byte, error) { return nil, errors.New("no") }

func TestLoadConfigDefaults(t *testing.T) {
	c, err := LoadConfig(env(nil), noFile)
	if err != nil {
		t.Fatal(err)
	}
	if c.IMAPPort != 1143 || c.SMTPPort != 1025 || c.MaxIMAP != 3 || c.StatusAddr != "127.0.0.1:8080" || c.AllowedTag != "tag:moose-lambda" {
		t.Fatalf("%+v", c)
	}
}

func TestLoadConfigRejectsBadValues(t *testing.T) {
	_, err := LoadConfig(env(map[string]string{
		"MOOSE_GATEWAY_STATUS_ADDR": "0.0.0.0:8080",
		"MOOSE_GATEWAY_MAX_IMAP":    "zero",
		"MOOSE_GATEWAY_IDLE":        "soon",
		"PROTON_BRIDGE_IMAP_HOST":   "a",
		"PROTON_BRIDGE_SMTP_HOST":   "b",
	}), noFile)
	if err == nil {
		t.Fatal("expected error")
	}
	for _, w := range []string{"loopback", "MAX_IMAP", "IDLE", "must match"} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("missing %q in %v", w, err)
		}
	}
}

func TestLoadConfigAuthKeyFile(t *testing.T) {
	c, err := LoadConfig(env(map[string]string{"MOOSE_GATEWAY_TS_AUTHKEY_FILE": "/k", "PROTON_BRIDGE_SMTP_HOST": "h"}),
		func(string) ([]byte, error) { return []byte(" key\n"), nil })
	if err != nil || c.AuthKey != "key" || c.UpstreamHost != "h" {
		t.Fatalf("%+v %v", c, err)
	}
	if _, err := LoadConfig(env(map[string]string{"MOOSE_GATEWAY_TS_AUTHKEY_FILE": "/k"}), noFile); err == nil {
		t.Fatal("expected unreadable key error")
	}
}
