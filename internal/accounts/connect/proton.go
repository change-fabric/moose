package connect

import "github.com/change-fabric/moose/internal/accounts/store"

// ProviderProton is the {provider} name of Proton Mail (through Bridge). It
// matches store.ProviderProton.
const ProviderProton = store.ProviderProton

// protonAdapter registers Proton in the Registry while email.proton.enabled is
// on, so its picker row is active and its accounts are labelled. It connects
// by form like smtpimap (the OAuth routes refuse it); the form itself is a
// later change, so nothing can be connected through it yet.
type protonAdapter struct{ smtpimapAdapter }

func (protonAdapter) Name() string  { return ProviderProton }
func (protonAdapter) Label() string { return "Proton Mail" }
func (protonAdapter) Help() string {
	return "Proton Mail through Proton Mail Bridge. Bridge keeps no drafts for moose, so a send is requested with the message itself and the approved bytes are submitted as they are."
}
