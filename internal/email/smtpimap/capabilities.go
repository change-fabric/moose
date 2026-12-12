package smtpimap

import "github.com/change-fabric/moose/internal/email/provider"

// Capabilities reports what this provider honestly does. Threading is done
// client-side from Message-ID, In-Reply-To and References, so Threads (server
// conversation threading) is false; mailboxes are folders, not labels; there is
// no native search dialect (Query becomes IMAP SEARCH); and SendDraft is the
// byte-exact path, so NativeDraftSend is false.
func (p *Provider) Capabilities() provider.Capabilities {
	return provider.Capabilities{
		Threads:         false,
		Labels:          false,
		SearchDialect:   provider.DialectNone,
		NativeDraftSend: false,
	}
}
