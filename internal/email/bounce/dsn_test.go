package bounce_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/email/bounce"
)

const sentID = "<7f3a9c21d04e4b58a1c2@example.com>"

var sentAt = time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)

func eval(t *testing.T, fixture, id string, at time.Time) bounce.Outcome {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", fixture))
	if err != nil {
		t.Fatal(err)
	}
	return bounce.Evaluate(raw, id, at)
}

func TestParseGmailDSN(t *testing.T) {
	o := eval(t, "gmail_dsn.eml", sentID, sentAt)
	if o.State != bounce.StateBounced || o.Status != "5.1.1" || o.Recipient != "nobody@dest.example" || o.Action != "failed" {
		t.Fatalf("outcome %+v", o)
	}
	if o.Diagnostic == "" {
		t.Error("no diagnostic")
	}
	// The id matches with or without angle brackets.
	if o := eval(t, "gmail_dsn.eml", "7f3a9c21d04e4b58a1c2@example.com", sentAt); o.State != bounce.StateBounced {
		t.Errorf("bare id: %+v", o)
	}
}

func TestFailed5xxIsBounce(t *testing.T) {
	for _, f := range []string{"gmail_dsn.eml", "postfix_dsn.eml", "exchange_ndr.eml", "text_bounce.eml", "text_bounce_base64.eml"} {
		if o := eval(t, f, sentID, sentAt); o.State != bounce.StateBounced || o.Status == "" {
			t.Errorf("%s: %+v", f, o)
		}
	}
}

func TestDelayed4xxIsDelayedNotBounce(t *testing.T) {
	if o := eval(t, "delayed_4xx.eml", sentID, sentAt); o.State != bounce.StateDelayed {
		t.Fatalf("outcome %+v", o)
	}
}

func TestDeliveredIsNotBounce(t *testing.T)     { notBounce(t, "delivered.eml") }
func TestRelayedIsNotBounce(t *testing.T)       { notBounce(t, "relayed.eml") }
func TestExpandedIsNotBounce(t *testing.T)      { notBounce(t, "expanded.eml") }
func TestUnrelatedMailIsNotBounce(t *testing.T) { notBounce(t, "unrelated.eml") }

// A mailer-daemon sender with no report part and the id only in prose proves nothing.
func TestForgedDaemonWithoutReportPartIsNotBounce(t *testing.T) { notBounce(t, "forged_daemon.eml") }

func notBounce(t *testing.T, fixture string) {
	t.Helper()
	if o := eval(t, fixture, sentID, sentAt); o.State != bounce.StateNone {
		t.Fatalf("%s: outcome %+v", fixture, o)
	}
}

func TestDSNForOtherMessageIDIsNotBounce(t *testing.T) {
	if o := eval(t, "gmail_dsn.eml", "<someone-else@example.com>", sentAt); o.State != bounce.StateNone {
		t.Fatalf("outcome %+v", o)
	}
	if o := eval(t, "text_bounce.eml", "<someone-else@example.com>", sentAt); o.State != bounce.StateNone {
		t.Fatalf("text: outcome %+v", o)
	}
}

func TestDSNBeforeSendTimeIsNotBounce(t *testing.T) {
	if o := eval(t, "gmail_dsn.eml", sentID, sentAt.Add(time.Hour)); o.State != bounce.StateNone {
		t.Fatalf("outcome %+v", o)
	}
}

func TestDSNWithinSendSkewCounts(t *testing.T) {
	// The notice is dated 12:05:00 (whole seconds); the send was recorded later.
	notice := sentAt.Add(5 * time.Minute)
	at := notice.Add(500 * time.Millisecond)
	if o := eval(t, "gmail_dsn.eml", sentID, at); o.State != bounce.StateBounced {
		t.Fatalf("subsecond: %+v", o)
	}
	if o := eval(t, "gmail_dsn.eml", sentID, notice.Add(bounce.SendSkew-time.Second)); o.State != bounce.StateBounced {
		t.Fatalf("within skew: %+v", o)
	}
}

// A version number in the quoted original's subject is not a failure code.
func TestQuotedVersionNumberIsNotPermanentFailure(t *testing.T) {
	notBounce(t, "text_delayed_quoted_version.eml")
}
