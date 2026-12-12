// Package connecttest holds provider adapters that never touch the network, for
// tests of the catalog, the accounts workspace and the API that serve it.
package connecttest

import (
	"context"

	"golang.org/x/oauth2"

	"github.com/change-fabric/moose/internal/accounts/connect"
	"github.com/change-fabric/moose/internal/email/provider"
)

// Google is a Google adapter whose profile lookup is canned.
func Google(address string) connect.Adapter {
	cfg := connect.GoogleConfig("fake-google-client", "fake-google-secret", "https://moose.test")
	return connect.NewGoogleAdapter(cfg, func(context.Context, oauth2.TokenSource) (connect.Profile, error) {
		return connect.Profile{Address: address}, nil
	})
}

// Microsoft is a Microsoft adapter whose profile lookup is canned. Its wording
// (admin consent, tenant help) is the real adapter's.
type Microsoft struct {
	*connect.MicrosoftAdapter
	// Prof is what the fake returns for any token. Set ProviderUID to a
	// personal tenant uid to play an Outlook.com account, and Caps.ReadOnly to
	// play an account that can only be read.
	Prof connect.Profile
}

// NewMicrosoft returns a fake Microsoft adapter answering with prof.
func NewMicrosoft(prof connect.Profile) *Microsoft {
	cfg := connect.MicrosoftConfig("fake-ms-client", "fake-ms-secret", "https://moose.test")
	return &Microsoft{MicrosoftAdapter: connect.NewMicrosoftAdapter(cfg), Prof: prof}
}

// Profile implements connect.Adapter without a network call.
func (m *Microsoft) Profile(context.Context, *oauth2.Token) (connect.Profile, error) {
	return m.Prof, nil
}

// ReadOnlyCaps are the capabilities of an account stored while its provider was
// read-only.
var ReadOnlyCaps = provider.Capabilities{ReadOnly: true}

// GoogleOnly is a Registry configured as a Google-only deployment.
func GoogleOnly() *connect.Registry { return connect.NewRegistry(Google("owner@example.com")) }

// WithMicrosoft is a Registry configured as email.microsoft.enabled: Google and
// Microsoft both registered.
func WithMicrosoft() *connect.Registry {
	return connect.NewRegistry(Google("owner@example.com"), NewMicrosoft(connect.Profile{Address: "owner@contoso.example", ProviderUID: "11111111-aaaa-bbbb-cccc-222222222222.33333333-dddd-eeee-ffff-444444444444"}))
}
