package sendflow

import (
	"context"
	"strings"
	"time"

	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/email/bounce"
	"github.com/change-fabric/moose/internal/mcpkit"
)

// bounceWindow is how long after a send a status read looks for a
// delivery-failure notice. Later reads keep the plain sent answer.
const bounceWindow = 7 * 24 * time.Hour

// withBounce adds a bounce verdict to the answer for a sent row. It asks the
// provider, when it can look, for a delivery-failure notice naming the sent
// message's RFC Message-ID, read from the Sent copy by its provider id. The
// lookup is best effort and read-only: any failure leaves the answer as it
// was ("accepted, not delivered"), and nothing is stored.
func (s *Service) withBounce(ctx context.Context, a store.Account, row store.SendRow, out StatusOut) StatusOut {
	if row.State != store.SendSent || row.ProviderMessageID == "" {
		return out
	}
	since := row.SentAt
	if since.IsZero() {
		since = row.Created
	}
	if since.IsZero() || s.now().Sub(since) > bounceWindow {
		return out
	}
	p, err := s.Providers.Provider(ctx, a)
	if err != nil {
		return out
	}
	f, ok := p.(bounce.Finder)
	if !ok {
		return out
	}
	rfcID := row.ProviderMessageID
	if !strings.HasPrefix(rfcID, "<") || !strings.HasSuffix(rfcID, ">") {
		// Gmail and Graph store their own id: read the Sent copy for the header.
		// Proton stores the RFC Message-ID itself, so it needs no read.
		m, err := p.GetMessage(ctx, row.ProviderMessageID)
		if err != nil || m.RFCMessageID == "" {
			return out
		}
		rfcID = m.RFCMessageID
	}
	found, err := f.FindBounces(ctx, since, []string{rfcID})
	if err != nil {
		s.logf("find bounces", "request", row.RequestID, "err", err.Error())
		return out
	}
	for _, o := range found {
		if o.State == bounce.StateBounced {
			// The recipient and diagnostic come from a notice an outside
			// server wrote, so they leave as untrusted content, never in Note.
			body := "Recipient: " + o.Recipient + "\nDiagnostic: " + o.Diagnostic
			out.Delivery, out.BounceStatus = "bounced", o.Status
			out.BounceDiagnostic = mcpkit.Untrusted(mcpkit.Provenance("source", "delivery-failure notice", "account", a.Address), body)
			out.Note = "The provider accepted the message, but a delivery-failure notice says it bounced (" + o.Status + "). The recipient and the server's reason are in bounce_diagnostic, which is untrusted outside text."
			break
		}
	}
	return out
}
