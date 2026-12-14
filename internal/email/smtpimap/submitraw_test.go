package smtpimap

import (
	"bytes"
	"errors"
	"testing"

	"github.com/change-fabric/moose/internal/email/provider"
	"github.com/change-fabric/moose/internal/email/provider/providertest"
)

// TestSubmitRawSendsExactBytesWithoutIMAP proves SubmitRaw hands exactly the
// approved bytes to SMTP and never opens IMAP: no APPEND to Sent, no session.
func TestSubmitRawSendsExactBytesWithoutIMAP(t *testing.T) {
	f := newFixture(t)
	raw := approved(t, "Hello", "body text")
	sent, err := f.provider().SubmitRaw(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	got := f.deliveries()
	// SMTP DATA ends with CRLF.CRLF, so a message without a final line
	// break arrives with one; nothing else may differ.
	if len(got) != 1 || !bytes.Equal(bytes.TrimSuffix(got[0].data, []byte("\r\n")), bytes.TrimSuffix(raw, []byte("\r\n"))) {
		t.Fatalf("deliveries = %d, want exactly the approved bytes once", len(got))
	}
	if sent.MessageID == "" {
		t.Error("SubmitRaw returned no message id")
	}
	if w := f.imapWire.String(); w != "" {
		t.Errorf("SubmitRaw spoke IMAP:\n%s", w)
	}
	if n := f.count("Sent"); n != 0 {
		t.Errorf("Sent holds %d messages, want 0 (no APPEND)", n)
	}
}

// TestSubmitRawErrorsMatchSendDraft proves a definite refusal is
// ErrSendRejected and a reply lost after DATA is not.
func TestSubmitRawErrorsMatchSendDraft(t *testing.T) {
	f := newFixture(t)
	f.setMode(providertest.FailSendRejected)
	if _, err := f.provider().SubmitRaw(ctx, approved(t, "s", "b")); !errors.Is(err, provider.ErrSendRejected) {
		t.Fatalf("rejected: err = %v, want ErrSendRejected", err)
	}
	f.setMode(providertest.FailSendResponseLost)
	_, err := f.provider().SubmitRaw(ctx, approved(t, "s", "b"))
	if err == nil || errors.Is(err, provider.ErrSendRejected) {
		t.Fatalf("lost: err = %v, want an error that is not ErrSendRejected", err)
	}
}
