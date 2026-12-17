// Package view computes the ApprovalView: everything an approval screen shows
// about one request, as versioned JSON. The standalone Go pages render from it
// and the React workspace reads the same JSON, so the two renderers cannot
// disagree about what the owner is approving.
//
// The view is presentation only. It carries the payload_sha256 the client
// echoes back on begin (items), which the server recomputes from the live
// request; a view is never trusted as authorization.
package view

import (
	"context"
	"encoding/json"
	"fmt"
	"net/mail"
	"strings"
	"time"

	"github.com/change-fabric/moose/internal/accounts/palette"
	"github.com/change-fabric/moose/internal/approver/api"
	"github.com/change-fabric/moose/internal/approver/store"
)

// Version is the schema version of ApprovalView. Bump it on any change a
// reader must know about.
const Version = 1

// States of a view. Pending is the only one that can be decided.
const (
	StatePending = "pending"
	// The settled request states mirror the store's.
	StateApproved = store.StatusApproved
	StateDenied   = store.StatusDenied
	StateExpired  = store.StatusExpired
	StateConsumed = store.StatusConsumed
	// StateNotFound is an id that names no request.
	StateNotFound = "not_found"
	// StatePreviewUnavailable is a pending request whose sealed preview is gone.
	StatePreviewUnavailable = "preview_unavailable"
	// StateBatchUnavailable is a batch with a child that is no longer pending.
	StateBatchUnavailable = "batch_unavailable"
)

// ApprovalView is one request as the owner sees it.
type ApprovalView struct {
	Version int    `json:"version"`
	ID      string `json:"id,omitempty"`
	Kind    string `json:"kind,omitempty"`
	// Workspace is false for a kind the approvals workspace never lists: a
	// dashboard sign-in is approved on its own page only.
	Workspace bool   `json:"workspace"`
	State     string `json:"state"`
	Title     string `json:"title"`
	Heading   string `json:"heading"`
	// Verb labels the approve button: "Approve & send", "Approve event",
	// "Enable sending", "Trust contact".
	Verb string `json:"verb,omitempty"`
	// Message says why a view is not pending.
	Message string `json:"message,omitempty"`
	// PayloadSHA256 covers the request payload. A client echoes it on begin so
	// the server can refuse a decision made on a request that changed.
	PayloadSHA256 string     `json:"payload_sha256,omitempty"`
	ExpiresAt     *time.Time `json:"expires_at,omitempty"`
	// NeedsFrom is true for the kinds that act from one of the owner's
	// accounts; approving them records the FROM confirmation (D7).
	NeedsFrom bool `json:"needs_from"`
	// RequiresAck is true when the view carries a look-alike warning.
	RequiresAck bool       `json:"requires_ack"`
	From        *From      `json:"from,omitempty"`
	Warnings    []Warning  `json:"warnings,omitempty"`
	Mail        *Mail      `json:"mail,omitempty"`
	Calendar    *Calendar  `json:"calendar,omitempty"`
	Trust       *Trust     `json:"trust,omitempty"`
	Dashboard   *Dashboard `json:"dashboard,omitempty"`
	// Items are the messages of a batch, each with the hash to echo.
	Items []Item `json:"items,omitempty"`
}

// Tokens are the derived colours of one account, every value a valid #rrggbb.
type Tokens struct {
	Ink      string `json:"ink"`
	Tint     string `json:"tint"`
	TintDark string `json:"tint_dark"`
	Border   string `json:"border"`
	Ring     string `json:"ring"`
	Overlay  string `json:"overlay"`
}

// TokensOf derives the tokens of a resolved look.
func TokensOf(l palette.Look) Tokens {
	d := l.D
	return Tokens{Ink: l.Ink, Tint: d.Tint, TintDark: d.TintDark, Border: d.Border, Ring: d.Ring, Overlay: d.Overlay}
}

// From is the sending (or organizing) account: the loudest element of a view.
type From struct {
	AccountID   string `json:"account_id,omitempty"`
	Nickname    string `json:"nickname,omitempty"`
	Address     string `json:"address"`
	Local       string `json:"local"`
	Domain      string `json:"domain"`
	DisplayName string `json:"display_name,omitempty"`
	// Provider and Services are always shown with the account, so two accounts
	// at one address read as two.
	Provider  string   `json:"source,omitempty"`
	Services  []string `json:"services,omitempty"`
	Monogram  string   `json:"monogram"`
	Color     string   `json:"color"`
	ColorName string   `json:"color_name"`
	Pattern   string   `json:"pattern"`
	// Logo is the id of the owner's logo for this account, empty when there is
	// none or when the view carries a look-alike warning: two accounts can wear
	// one logo, so it must not vouch for an address that needs comparing.
	Logo   string `json:"logo,omitempty"`
	Tokens Tokens `json:"tokens"`
	// ShowNick is false when the nickname is only the address, so the address
	// is shown once.
	ShowNick bool `json:"show_nick"`
	// Eyebrow is the line above the account: what the account is doing.
	Eyebrow string `json:"eyebrow"`
	Region  string `json:"region"`
	// ConfirmLabel names the account and the act that approving confirms.
	ConfirmLabel string `json:"confirm_label"`
	LastSent     string `json:"last_sent,omitempty"`
}

// Mail is an email to be sent.
type Mail struct {
	// Header is the From header of the message.
	Header  string      `json:"from"`
	To      []Recipient `json:"to"`
	Cc      []Recipient `json:"cc,omitempty"`
	Bcc     []Recipient `json:"bcc,omitempty"`
	Subject string      `json:"subject"`
	// Body is plain text written by someone else. It is never markup: a
	// renderer escapes it.
	Body string `json:"body"`
	// HTML is true when the message has an HTML body too. Body is then the
	// text alternative and Extracted is what the HTML reads as; both are plain
	// text a renderer escapes.
	HTML         bool     `json:"html,omitempty"`
	Extracted    string   `json:"extracted,omitempty"`
	TextMismatch bool     `json:"text_mismatch,omitempty"`
	LinkWarnings []string `json:"link_warnings,omitempty"`
	Flags        []Flag   `json:"flags,omitempty"`
	// TrustChanges are contacts that approving also marks as trusted.
	TrustChanges []api.TrustChange `json:"trust_changes,omitempty"`
	// Semantic is true for providers that re-serialise a message on send: the
	// approval is for these fields, not for exact bytes.
	Semantic     bool   `json:"semantic,omitempty"`
	RFC822SHA256 string `json:"rfc822_sha256"`
}

// Recipient is one address with the policy flags that name it.
type Recipient struct {
	Address string   `json:"address"`
	Flags   []string `json:"flags,omitempty"`
}

// Flag is one recipient policy flag. Address is empty for a message-wide flag.
type Flag struct {
	Flag    string `json:"flag"`
	Address string `json:"address,omitempty"`
	Text    string `json:"text"`
}

// Trust is a contact-trust batch.
type Trust struct {
	Account string            `json:"account"`
	Changes []api.TrustChange `json:"changes"`
}

// Dashboard is a dashboard sign-in.
type Dashboard struct {
	ClientName   string `json:"client_name"`
	ClientID     string `json:"client_id"`
	RedirectHost string `json:"redirect_host"`
}

// Item is one message of a batch.
type Item struct {
	ID            string `json:"id"`
	PayloadSHA256 string `json:"payload_sha256"`
	Mail          *Mail  `json:"mail"`
}

// Source is where a view reads from. *store.Store is one.
type Source interface {
	Fresh(ctx context.Context, id string, now time.Time) (store.Request, error)
	Preview(ctx context.Context, r store.Request) ([]byte, error)
	// Hydrate fills Payload from the sealed history row (or a legacy row).
	Hydrate(ctx context.Context, r store.Request) (store.Request, error)
}

// NotFound is the view of an id that names no request.
func NotFound() *ApprovalView {
	return &ApprovalView{
		Version: Version, State: StateNotFound, Title: "Approval not found", Heading: "Not found",
		Message: "This approval link is not valid.",
	}
}

func verb(kind string, trusts int) string {
	switch kind {
	case api.KindEmailSend, api.KindEmailSendBatch:
		return "Approve & send"
	case api.KindCalendarInvite:
		return "Approve event"
	case api.KindAccountSendEnable:
		return "Enable sending"
	case api.KindAccountInviteEnable:
		return "Enable invitations"
	case api.KindContactTrustBatch:
		if trusts == 1 {
			return "Trust contact"
		}
		return "Trust contacts"
	case api.KindDashboardSession:
		return "Approve sign-in"
	}
	return "Approve"
}

func stateText(status string) (heading, msg string) {
	switch status {
	case store.StatusApproved:
		return "Approved", "This request was approved. You can close this page."
	case store.StatusDenied:
		return "Denied", "This request was denied. Nothing was sent or changed."
	case store.StatusExpired:
		return "Expired", "This request expired before it was decided. To try again, ask Claude for a new one."
	case store.StatusConsumed:
		return "Already used", "This approval has been used. It cannot be used again."
	}
	return "Not available", "This request cannot be decided."
}

// Build computes the view of req. A request that is not pending, or whose
// preview is gone, gets a view that says so and carries no content.
func Build(ctx context.Context, src Source, req store.Request, now time.Time) (*ApprovalView, error) {
	v := &ApprovalView{
		Version: Version, ID: req.ID, Kind: req.Kind, Workspace: req.Kind != api.KindDashboardSession,
		State: req.Status, Title: "Approval request", Heading: "Approval request",
		PayloadSHA256: req.PayloadSHA256, NeedsFrom: api.FromKinds(req.Kind),
	}
	if req.Status != store.StatusPending {
		v.Heading, v.Message = stateText(req.Status)
		if req.Status == store.StatusApproved && api.IsSendKind(req.Kind) {
			v.Message = "Approved. It sends on its own; you do not need to return to your chat."
		}
		v.Title = v.Heading
		return v, nil
	}
	exp := req.Expires.UTC()
	v.ExpiresAt = &exp
	pv, err := loadPreview(ctx, src, req)
	if err != nil {
		v.State, v.Heading, v.Message = StatePreviewUnavailable, "Preview unavailable", "The preview for this request is no longer available, so it cannot be approved. Ask for a new request."
		v.PayloadSHA256, v.ExpiresAt, v.NeedsFrom = "", nil, false
		return v, nil
	}
	if req, err = src.Hydrate(ctx, req); err != nil {
		return nil, fmt.Errorf("view: stored payload: %w", err)
	}
	parsed, err := api.ParsePayload(req.Kind, req.Payload)
	if err != nil {
		return nil, fmt.Errorf("view: stored payload: %w", err)
	}
	v.State = StatePending
	out, err := fillContent(ctx, src, v, req, pv, parsed, now)
	if err != nil || out != v {
		return out, err
	}
	return v, nil
}

// fillContent adds the kind's content to v. A nil src leaves a batch without
// its messages (history keeps no child content). It returns a different view
// when the request cannot be shown after all.
func fillContent(ctx context.Context, src Source, v *ApprovalView, req store.Request, pv api.Preview, parsed api.Parsed, now time.Time) (*ApprovalView, error) {
	if v.NeedsFrom {
		v.From, v.Warnings = newFrom(pv, req.AccountID, req.FromAddress, req.Kind, now)
		v.RequiresAck = len(v.Warnings) > 0
	}
	switch req.Kind {
	case api.KindEmailSend:
		v.Title, v.Heading = "Approve email", "Approve this email"
		v.Mail = mailOf(pv, *parsed.Email)
	case api.KindAccountSendEnable:
		v.Title, v.Heading = "Enable sending", "Enable sending from this account"
	case api.KindCalendarInvite:
		v.Calendar = NewCalendar(*parsed.Invite)
		switch parsed.Invite.Operation {
		case api.CalOpCreate:
			v.Title, v.Heading = "Approve invitation", "Approve this invitation"
		case api.CalOpUpdate:
			v.Title, v.Heading = "Approve event update", "Approve this event update"
		default:
			v.Title, v.Heading = "Approve cancellation", "Approve this cancellation"
		}
	case api.KindAccountInviteEnable:
		v.Title, v.Heading = "Enable invitations", "Enable invitations from this account"
	case api.KindContactTrustBatch:
		v.Title, v.Heading = "Trust contacts", "Trust these addresses"
		name := pv.Nickname
		if name == "" {
			name = parsed.Trust.AccountID
		}
		v.Trust = &Trust{Account: name, Changes: parsed.Trust.Changes}
	case api.KindDashboardSession:
		v.Title, v.Heading = "Sign in", "Sign in to moose"
		d := parsed.Dashboard
		v.Dashboard = &Dashboard{ClientName: d.ClientName, ClientID: d.ClientID, RedirectHost: d.RedirectURIHost}
	case api.KindEmailSendBatch:
		v.Title, v.Heading = "Approve batch", fmt.Sprintf("Approve %d emails from one account", len(parsed.Batch.Items))
		if src == nil {
			break
		}
		for _, it := range parsed.Batch.Items {
			child, err := src.Fresh(ctx, it.RequestID, now)
			var cpv api.Preview
			if err == nil && child.Status == store.StatusPending {
				cpv, err = loadPreview(ctx, src, child)
			}
			if err != nil || child.Status != store.StatusPending {
				return unavailableBatch(v), nil
			}
			if child, err = src.Hydrate(ctx, child); err != nil {
				return nil, fmt.Errorf("view: stored batch item payload: %w", err)
			}
			cp, err := api.ParsePayload(api.KindEmailSend, child.Payload)
			if err != nil {
				return nil, fmt.Errorf("view: stored batch item payload: %w", err)
			}
			v.Items = append(v.Items, Item{ID: child.ID, PayloadSHA256: child.PayloadSHA256, Mail: mailOf(cpv, *cp.Email)})
		}
	}
	v.Verb = verb(req.Kind, trustCount(v))
	return v, nil
}

func trustCount(v *ApprovalView) int {
	if v.Trust == nil {
		return 0
	}
	return len(v.Trust.Changes)
}

func unavailableBatch(v *ApprovalView) *ApprovalView {
	v.State, v.Heading = StateBatchUnavailable, "Batch not available"
	v.Message = "One of the messages in this batch is no longer pending, so the batch cannot be approved. Ask for a new request."
	v.From, v.Warnings, v.RequiresAck, v.Items, v.Verb = nil, nil, false, nil, ""
	v.PayloadSHA256, v.ExpiresAt, v.NeedsFrom = "", nil, false
	return v
}

func loadPreview(ctx context.Context, src Source, req store.Request) (api.Preview, error) {
	raw, err := src.Preview(ctx, req)
	if err != nil {
		return api.Preview{}, err
	}
	var pv api.Preview
	if err := json.Unmarshal(raw, &pv); err != nil {
		return api.Preview{}, err
	}
	return pv, nil
}

func newFrom(pv api.Preview, accountID, address, kind string, now time.Time) (*From, []Warning) {
	col := palette.Resolve(pv.Color, pv.Pattern, pv.ColorIndex)
	local, domain := address, ""
	if i := strings.LastIndex(address, "@"); i >= 0 {
		local, domain = address[:i], address[i+1:]
	}
	nick := pv.Nickname
	mono := "?"
	if r := []rune(strings.TrimSpace(nick)); len(r) > 0 {
		mono = strings.ToUpper(string(r[0]))
	}
	f := &From{
		AccountID: accountID, Nickname: nick, Address: address, Local: local, Domain: domain, DisplayName: pv.DisplayName, Provider: pv.Provider, Services: pv.Services,
		Monogram: mono, Color: col.Hex, ColorName: col.Name, Pattern: col.Pattern, Tokens: TokensOf(col),
		ShowNick:     !sameAddress(nick, address),
		Eyebrow:      eyebrow(kind),
		Region:       fmt.Sprintf("Sending account: %s, %s, colour %s", nick, address, col.Name),
		ConfirmLabel: confirmLabel(kind, nick, address),
	}
	if pv.LastSent != nil && !pv.LastSent.At.IsZero() {
		who := "recipients"
		if pv.LastSent.Recipients == 1 {
			who = "recipient"
		}
		f.LastSent = fmt.Sprintf("Last sent from this account %s ago to %d %s", Since(now, pv.LastSent.At), pv.LastSent.Recipients, who)
	}
	warnings := LookAlikes(Account{ID: accountID, Nickname: nick, Address: address, DisplayName: pv.DisplayName}, pv.Siblings)
	if len(warnings) == 0 {
		f.Logo = pv.Logo
	}
	return f, warnings
}

func sameAddress(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

func confirmLabel(kind, nick, address string) string {
	who := address
	if nick != "" && !sameAddress(nick, address) {
		who = fmt.Sprintf("%s (%s)", nick, address)
	}
	switch kind {
	case api.KindAccountSendEnable:
		return "Enable sending from " + who
	case api.KindAccountInviteEnable:
		return "Enable invitations from " + who
	case api.KindCalendarInvite:
		return "Send invitations from " + who
	}
	return "Send from " + who
}

// eyebrow is the lead-in of the FROM banner: the organizer account for the
// calendar kinds, the sending account for the rest.
func eyebrow(kind string) string {
	switch kind {
	case api.KindCalendarInvite, api.KindAccountInviteEnable:
		return "Organizer account"
	}
	return "Sending from"
}

// Since is a short age: "3h", "2d".
func Since(now, then time.Time) string {
	d := now.Sub(then)
	switch {
	case d < time.Minute:
		return "under a minute"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

// FlagText is the sentence for a recipient policy flag.
func FlagText(f api.SoftFlag) string {
	label := map[string]string{
		"new_recipient": "New recipient", "external_domain": "External domain",
		"bcc": "Bcc recipient", "many_recipients": "More than 10 recipients",
		"reply_account_differs": "Reply from a different account than the one that received the message",
	}[f.Flag]
	if label == "" {
		label = f.Flag
	}
	if f.Address != "" {
		return label + ": " + f.Address
	}
	return label
}

func mailOf(pv api.Preview, p api.EmailSendPayload) *Mail {
	m := &Mail{RFC822SHA256: p.RFC822SHA256, TrustChanges: p.TrustChanges, Semantic: pv.SemanticMatch}
	var msg api.Message
	if pv.Message != nil {
		msg = *pv.Message
	}
	m.Header, m.Subject, m.Body = msg.From, msg.Subject, msg.Body
	m.HTML, m.Extracted, m.TextMismatch, m.LinkWarnings = msg.HTML, msg.Extracted, msg.TextMismatch, msg.LinkWarnings
	for _, f := range p.SoftFlags {
		m.Flags = append(m.Flags, Flag{Flag: f.Flag, Address: f.Address, Text: FlagText(f)})
	}
	m.To, m.Cc, m.Bcc = recipients(msg.To, m.Flags), recipients(msg.Cc, m.Flags), recipients(msg.Bcc, m.Flags)
	return m
}

func recipients(list []string, flags []Flag) []Recipient {
	var out []Recipient
	for _, a := range list {
		r := Recipient{Address: a}
		bare := strings.ToLower(a)
		if p, err := mail.ParseAddress(a); err == nil {
			bare = strings.ToLower(p.Address)
		}
		for _, f := range flags {
			if f.Address != "" && strings.EqualFold(f.Address, bare) {
				r.Flags = append(r.Flags, f.Flag)
			}
		}
		out = append(out, r)
	}
	return out
}

// BuildHistory is the view of a decided request from its sealed history
// content: the payload and preview kept for content_days. State is the
// request's status. A batch shows no messages, since their content is kept
// with each message's own row. It is never used to decide anything.
func BuildHistory(req store.Request, payload, preview []byte, now time.Time) (*ApprovalView, error) {
	v := &ApprovalView{
		Version: Version, ID: req.ID, Kind: req.Kind, Workspace: req.Kind != api.KindDashboardSession,
		State: req.Status, Title: "Approval request", Heading: "Approval request",
		PayloadSHA256: req.PayloadSHA256, NeedsFrom: api.FromKinds(req.Kind),
	}
	var pv api.Preview
	if len(preview) > 0 {
		if err := json.Unmarshal(preview, &pv); err != nil {
			return nil, fmt.Errorf("view: history preview: %w", err)
		}
	}
	parsed, err := api.ParsePayload(req.Kind, payload)
	if err != nil {
		return nil, fmt.Errorf("view: history payload: %w", err)
	}
	if req.FromAddress == "" {
		req.FromAddress = pv.FromAddress
	}
	out, err := fillContent(context.Background(), nil, v, req, pv, parsed, now)
	if out != nil {
		out.RequiresAck = false // nothing is decided from a history view
	}
	return out, err
}
