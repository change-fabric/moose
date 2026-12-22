// Package proton is the Proton Mail provider: Proton Mail Bridge spoken to
// through the SMTP and IMAP provider (internal/email/smtpimap), with drafts
// turned off. Bridge 3.27.2 drops the custom IMAP keywords smtpimap drafts
// need (the real-Bridge acceptance run), so the provider reports
// Capabilities.NoDraft: a send request carries a composed message, and the
// approved bytes go out with SubmitRaw, which files no Sent copy because
// Bridge files its own.
package proton

import (
	"context"
	"fmt"

	"github.com/change-fabric/moose/internal/email/provider"
	"github.com/change-fabric/moose/internal/email/smtpimap"
)

// Provider is a Proton Mail account behind Bridge.
type Provider struct {
	*smtpimap.Provider
}

// New builds the provider from an smtpimap config.
func New(cfg smtpimap.Config) (*Provider, error) {
	cfg.MatchHeadersLocally = true
	p, err := smtpimap.New(cfg)
	if err != nil {
		return nil, err
	}
	return &Provider{Provider: p}, nil
}

var errNoDrafts = fmt.Errorf("%w: Proton Mail keeps no moose drafts; pass the message to email_request_send instead", provider.ErrUnsupported)

// Capabilities is smtpimap's, plus NoDraft.
func (p *Provider) Capabilities() provider.Capabilities {
	c := p.Provider.Capabilities()
	c.NoDraft = true
	return c
}

// CreateDraft is unsupported: Bridge does not keep drafts moose can find again.
func (p *Provider) CreateDraft(context.Context, provider.DraftInput) (provider.Draft, error) {
	return provider.Draft{}, errNoDrafts
}

// UpdateDraft is unsupported.
func (p *Provider) UpdateDraft(context.Context, string, provider.DraftInput) (provider.Draft, error) {
	return provider.Draft{}, errNoDrafts
}

// GetDraftRaw is unsupported.
func (p *Provider) GetDraftRaw(context.Context, string) ([]byte, error) { return nil, errNoDrafts }

// DeleteDraft is unsupported.
func (p *Provider) DeleteDraft(context.Context, string) error { return errNoDrafts }

// SendDraft is unsupported: a proton send goes through SubmitRaw only, so a
// caller on the draft path fails loudly instead of sending.
func (p *Provider) SendDraft(context.Context, []byte, string) (provider.SentMessage, error) {
	return provider.SentMessage{}, errNoDrafts
}

var (
	_ provider.Provider     = (*Provider)(nil)
	_ provider.RawSubmitter = (*Provider)(nil)
)
