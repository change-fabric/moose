package connect

import (
	"github.com/change-fabric/moose/internal/accounts/scopes"
	"github.com/change-fabric/moose/internal/email/provider"
)

// Availability says whether a provider can be connected on this deployment.
type Availability string

const (
	// Active providers have an adapter in the Registry and take a connect.
	Active Availability = "active"
	// ComingSoon providers are listed and disabled. They have no route, make no
	// network call and offer no waitlist.
	ComingSoon Availability = "coming_soon"
)

// SendMode is what the provider can do with an approved send.
type SendMode string

const (
	// SendApproval sends after the owner's passkey approval.
	SendApproval SendMode = "approval"
	// SendReadOnly is an account that can be read but not drafted or sent from
	// (provider.Capabilities.ReadOnly).
	SendReadOnly SendMode = "read_only"
	// SendUnsupported means the provider cannot send through moose at all.
	SendUnsupported SendMode = "unsupported"
)

// Capabilities are the three capability rows an account shows.
type Capabilities struct {
	Read     bool     `json:"read"`
	Send     SendMode `json:"send"`
	Calendar bool     `json:"calendar"`
}

// State kinds.
const (
	StateAuth       = "auth"       // what the consent screen or tenant may ask
	StateReconnect  = "reconnect"  // why an account needs the owner to reconnect
	StateCapability = "capability" // a limit on one capability row
)

// State is one named condition a provider can be in, with the words for it. The
// workspace looks states up by ID and never writes provider copy itself.
type State struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	Title string `json:"title"`
	Help  string `json:"help"`
}

// Entry is one provider in the picker and on account rows.
type Entry struct {
	ID           string       `json:"id"`
	Label        string       `json:"label"`
	Availability Availability `json:"availability"`
	// Mark is the file name under web/src/assets/providers, empty when the
	// provider has no committed mark (the UI then shows a dashed placeholder).
	Mark         string       `json:"mark"`
	Capabilities Capabilities `json:"capabilities"`
	Help         string       `json:"help"`
	States       []State      `json:"states"`
	// Connect is ConnectKindCredentials or ConnectKindPinned when the provider
	// connects with a form of its own; empty means the usual OAuth redirect.
	Connect string `json:"connect,omitempty"`
}

// State returns the entry's state with the given id.
func (e Entry) State(id string) (State, bool) {
	for _, s := range e.States {
		if s.ID == id {
			return s, true
		}
	}
	return State{}, false
}

// For returns the capabilities one stored account has: the entry's, with send
// read only when the account's provider capabilities say so (an account stored
// while its provider was read-only keeps that limit until it reconnects).
func (e Entry) For(caps provider.Capabilities) Capabilities {
	c := e.Capabilities
	if caps.ReadOnly && c.Send == SendApproval {
		c.Send = SendReadOnly
	}
	return c
}

// TenantState names which tenant kind an account's provider uid belongs to,
// for providers whose entry distinguishes them (StatePersonal or
// StateWorkTenant). It is empty for a provider with no such distinction.
func (e Entry) TenantState(providerUID string) string {
	if _, ok := e.State(StatePersonal); !ok {
		return ""
	}
	if scopes.IsPersonalMicrosoft(providerUID) {
		return StatePersonal
	}
	return StateWorkTenant
}

// Catalog state ids. Callers refer to these, never to provider names.
const (
	StateAdminConsent  = "admin_consent"
	StateWorkTenant    = "work_tenant"
	StatePersonal      = "personal_tenant"
	StateUnverifiedApp = "unverified_app"
	StateNeedsReauth   = "needs_reauth"
	StateSendReadOnly  = "send_read_only"
)

// known is what moose knows about a provider apart from the live deployment:
// its mark, capabilities and the words for its states. Whether it is active is
// not here; that comes from the Registry.
type known struct {
	id, label, mark string
	read            bool
	send            SendMode
	calendar        bool
	soonHelp        string
	states          []State
	// credentials marks a provider that connects by form; hideOff leaves it out
	// of the catalog entirely while it is not registered.
	credentials, hideOff bool
	// pinned marks a form provider whose owner confirms a certificate
	// fingerprint (ConnectKindPinned); the entry says so only while active.
	pinned bool
	// keepLabel keeps the picker label over the adapter's own Label.
	keepLabel bool
}

var knownProviders = []known{
	{
		id: ProviderGoogle, label: "Google", mark: "google-g.svg",
		read: true, send: SendApproval, calendar: hasService(scopes.Google, scopes.Calendar),
		soonHelp: "Google is not connected on this deployment.",
		states: []State{
			{ID: StateUnverifiedApp, Kind: StateAuth, Title: "Unverified app warning",
				Help: "Before you continue, note the address of this page. If Google then warns that the app is unverified, click Advanced: it names an address. If that address differs from the one you noted, or none is shown, stop. If it matches, continue to it and allow both permissions."},
			{ID: StateNeedsReauth, Kind: StateReconnect, Title: "Reconnect Google",
				Help: "Google revoked or expired the grant. Reconnect the same mailbox to restore it."},
		},
	},
	{
		id: ProviderGoogleCalendar, label: "Google calendar only", mark: "google-g.svg",
		read: false, send: SendUnsupported, calendar: true, hideOff: true, keepLabel: true,
		states: []State{
			{ID: StateUnverifiedApp, Kind: StateAuth, Title: "Unverified app warning",
				Help: "Before you continue, note the address of this page. If Google then warns that the app is unverified, click Advanced: it names an address. If that address differs from the one you noted, or none is shown, stop. If it matches, continue to it and allow both calendar permissions."},
			{ID: StateGoogle403, Kind: StateAuth, Title: "Google shows a 403 access denied page",
				Help: "Google is blocking this app for that account before moose sees anything, and nothing was saved. The owner checks the Google Cloud OAuth consent screen: whether it is published or in testing (a testing app only admits listed test users), that the account is a test user, and that no Google Workspace admin setting restricts third-party apps. Then connect again."},
			{ID: StateNeedsReauth, Kind: StateReconnect, Title: "Reconnect Google calendar",
				Help: "Google revoked or expired the grant. Reconnect the same calendar to restore it."},
		},
	},
	{
		id: ProviderMicrosoft, label: "Microsoft", mark: "microsoft-mssymbol.svg",
		read: true, send: SendApproval, calendar: hasService(scopes.Microsoft, scopes.Calendar),
		soonHelp: "Microsoft is coming soon.",
		states: []State{
			{ID: StateAdminConsent, Kind: StateAuth, Title: "Your organization needs to approve moose",
				Help: "A Microsoft 365 administrator has to approve moose before anyone in the organization can connect. Open the admin consent link yourself if you are the administrator, or send it to them."},
			{ID: StateWorkTenant, Kind: StateAuth, Title: "Work or school account",
				Help: "Work and school accounts may need an administrator to approve moose first."},
			{ID: StatePersonal, Kind: StateAuth, Title: "Personal account",
				Help: "Personal Outlook.com accounts approve moose themselves; no administrator is involved."},
			{ID: StateNeedsReauth, Kind: StateReconnect, Title: "Reconnect Microsoft",
				Help: "Microsoft revoked or expired the grant, or the tenant withdrew its approval. Reconnect the same mailbox to restore it."},
			{ID: StateSendReadOnly, Kind: StateCapability, Title: "Send is read only",
				Help: "This account can be read, but drafts and sending are not available on it. Reconnect it to ask for send permission."},
		},
	},
	{
		id: ProviderSMTPIMAP, label: "Other mail (SMTP and IMAP)", mark: "",
		read: true, send: SendApproval, calendar: false, credentials: true, hideOff: true,
		states: []State{
			{ID: StateNeedsReauth, Kind: StateReconnect, Title: "Reconnect this mailbox",
				Help: "The mail server refused the saved login. Connect the same address again with the current password to restore it."},
		},
	},
	{
		id: ProviderProton, label: "Proton Mail", mark: "proton-logomark.svg",
		read: true, send: SendApproval, calendar: false, pinned: true,
		soonHelp: "Proton Mail is coming soon.",
	},
}

func hasService(provider, service string) bool {
	return len(scopes.Required(provider, service, "")) > 0
}

// Catalog lists every provider the picker shows, in a fixed order: the known
// providers first, then any other registered adapter. A provider is active
// exactly when the Registry holds its adapter, so config stays the one source
// of truth: Microsoft is coming soon until email.microsoft.enabled registers
// its adapter, and Proton is coming soon until email.proton.enabled registers
// its adapter.
func (r *Registry) Catalog() []Entry {
	var out []Entry
	seen := map[string]bool{}
	for _, k := range knownProviders {
		seen[k.id] = true
		if _, err := r.Get(k.id); err != nil && k.hideOff {
			continue
		}
		out = append(out, r.entry(k))
	}
	for _, name := range r.Names() {
		if seen[name] {
			continue
		}
		a, _ := r.Get(name)
		out = append(out, Entry{
			ID: name, Label: a.Label(), Availability: Active,
			Capabilities: Capabilities{Read: true, Send: SendApproval},
			Help:         a.Help(), States: []State{},
		})
	}
	return activeFirst(out)
}

// activeFirst is a stable partition: active providers, then coming-soon ones,
// each group keeping its order, so every client lists what can be connected
// before what cannot.
func activeFirst(in []Entry) []Entry {
	out := make([]Entry, 0, len(in))
	for _, want := range []Availability{Active, ComingSoon} {
		for _, e := range in {
			if e.Availability == want {
				out = append(out, e)
			}
		}
	}
	return out
}

func (r *Registry) entry(k known) Entry {
	e := Entry{ID: k.id, Label: k.label, Mark: k.mark, Availability: ComingSoon, Help: k.soonHelp,
		Capabilities: Capabilities{Read: k.read, Send: k.send, Calendar: k.calendar},
		States:       append([]State{}, k.states...)}
	if a, err := r.Get(k.id); err == nil {
		e.Availability = Active
		if !k.keepLabel {
			e.Label = a.Label()
		}
		e.Help = a.Help()
		if k.pinned {
			e.Connect = ConnectKindPinned
		}
	}
	if k.credentials {
		e.Connect = ConnectKindCredentials
	}
	if e.Availability == ComingSoon {
		// A disabled row offers nothing: no capabilities to claim, no states.
		e.Capabilities = Capabilities{Send: SendUnsupported}
		e.States = []State{}
	}
	return e
}

// CatalogEntry returns one provider's entry by id.
func (r *Registry) CatalogEntry(id string) (Entry, bool) {
	for _, e := range r.Catalog() {
		if e.ID == id {
			return e, true
		}
	}
	return Entry{}, false
}
