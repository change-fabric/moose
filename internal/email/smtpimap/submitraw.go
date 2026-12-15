package smtpimap

import (
	"context"

	"github.com/change-fabric/moose/internal/email/provider"
)

// SubmitRaw submits exactly raw over SMTP, with Bcc removed from the header
// and kept in the envelope, and files no Sent copy. It is the send for
// servers that file their own Sent copy and keep no drafts (Proton Mail
// Bridge): an APPEND to Sent there would duplicate it. Errors map as in
// SendDraft: a definite 5xx is ErrSendRejected, a connection lost after DATA
// is returned as is because the message may have been delivered.
func (p *Provider) SubmitRaw(ctx context.Context, raw []byte) (provider.SentMessage, error) {
	return p.submitApproved(ctx, raw)
}
