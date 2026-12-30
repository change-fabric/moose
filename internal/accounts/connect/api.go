package connect

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/change-fabric/moose/internal/accounts/palette"
	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/webui"
)

// The accounts JSON API behind the React workspace. It sits under APIPrefix,
// takes the same workspace session as the pages, and checks a header CSRF token
// on every mutation. It is built from rows() (page.go), so what the old page
// said about an account (can it reconnect, can it enable send, why not) is what
// the API says. Nothing here names a provider: labels, marks, capabilities and
// every state's wording come from the Catalog (catalog.go).
//
// OAuth start and reconnect are not here. They are top-level form POSTs to
// /connect/{provider}/start because the browser must follow the provider's
// redirect.
const APIPrefix = "/connect/api/"

// Account capability ids.
const (
	CapRead     = "read"
	CapSend     = "send"
	CapCalendar = "calendar"
)

// Action ids. enable-send and grant-calendar are API calls that return where to
// go next; reconnect and refresh-consent are form posts to the provider's
// start route; disable-send changes the account in place.
const (
	ActReconnect      = "reconnect"
	ActRefreshConsent = "refresh-consent"
	ActEnableSend     = "enable-send"
	ActDisableSend    = "disable-send"
	ActGrantCalendar  = "grant-calendar"
)

// Action is something the owner can do on an account or capability.
type Action struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	// Form is set on a Reconnect that reopens the provider's connect form
	// instead of posting to an OAuth start route.
	Form bool `json:"form,omitempty"`
}

// CapabilityView is one capability row of an expanded account.
type CapabilityView struct {
	ID string `json:"id"`
	// State is a stable machine value: ok, needs_reconnect, error, off, on,
	// read_only, unsupported, unavailable, granted, partial, not_granted.
	State   string   `json:"state"`
	Summary string   `json:"summary"`
	Note    string   `json:"note,omitempty"`
	Actions []Action `json:"actions"`
}

// ColorView is everything a client needs to paint one account. Values are
// derived on the server from the stored hex, so a raw string never reaches CSS.
type ColorView struct {
	Name     string `json:"name"`
	Hex      string `json:"hex"`
	Ink      string `json:"ink"`
	Overlay  string `json:"overlay"`
	Tint     string `json:"tint"`
	TintDark string `json:"tint_dark"`
	Border   string `json:"border"`
	Ring     string `json:"ring"`
	Pattern  string `json:"pattern"`
	// Preset is true when Hex is one of the presets.
	Preset bool `json:"preset"`
}

// AccountView is one account in the API.
type AccountView struct {
	ID          string `json:"id"`
	Address     string `json:"address"`
	DisplayName string `json:"display_name,omitempty"`
	Nickname    string `json:"nickname,omitempty"`
	// Provider is the catalog id; the client looks the label and mark up there.
	Provider    string    `json:"provider"`
	Status      string    `json:"status"`
	StatusLabel string    `json:"status_label"`
	Attention   bool      `json:"attention"`
	IsDefault   bool      `json:"is_default"`
	Color       ColorView `json:"color"`
	// Logo is the id of the account's logo, for GET accounts/{id}/logo/{logo}.
	// Absent when there is none and the client paints the colour alone.
	Logo string `json:"logo,omitempty"`
	// Signature is the plain-text sign-off moose appends to this account's
	// messages. Only this page sets it; no MCP tool reads or writes it.
	Signature string `json:"signature,omitempty"`
	// LastUsed is the sentence the page used ("Last used by Claude ...").
	LastUsed      string `json:"last_used"`
	Problem       string `json:"problem,omitempty"`
	LastError     string `json:"last_error,omitempty"`
	CanDisconnect bool   `json:"can_disconnect"`
	// States are the catalog state ids that apply to this account (a tenant
	// kind, a reconnect reason, a read-only send); the client prints the
	// catalog's title and help for each.
	States       []string         `json:"states"`
	Actions      []Action         `json:"actions"`
	Capabilities []CapabilityView `json:"capabilities"`
	// Services lists what the account granted ("mail", "calendar"); the page
	// shows a chip only for the services it holds.
	Services []string `json:"services"`
}

// Preset is one entry of the 8-colour palette.
type Preset struct {
	Name string `json:"name"`
	Hex  string `json:"hex"`
	Ink  string `json:"ink"`
}

// AccountsResponse is GET /connect/api/accounts.
type AccountsResponse struct {
	Accounts []AccountView `json:"accounts"`
	Catalog  []Entry       `json:"catalog"`
	Presets  []Preset      `json:"presets"`
	// CSRF is the token to send back in the X-CSRF-Token header.
	CSRF            string `json:"csrf"`
	ApproverReady   bool   `json:"approver_ready"`
	CalendarEnabled bool   `json:"calendar_enabled"`
	Summary         string `json:"summary,omitempty"`
	Notice          string `json:"notice,omitempty"`
	// NoticeBad marks a notice that still needs the owner: the sign-in worked
	// but the calendar refused moose, or a disconnect that Google did not confirm.
	NoticeBad bool `json:"notice_bad,omitempty"`
	// SendNote says why Enable send is unavailable everywhere, when it is.
	SendNote string `json:"send_note,omitempty"`
}

// APIError is the body of every non-2xx API answer.
type APIError struct {
	Error APIErrorBody `json:"error"`
}

// APIErrorBody is {code, message, action?}.
type APIErrorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Action  *Link  `json:"action,omitempty"`
}

// Link is a follow-up the client can offer on an error.
type Link struct {
	Label string `json:"label"`
	Href  string `json:"href"`
}

// ActionResponse answers a mutation: the updated account, or where to go next.
type ActionResponse struct {
	Account     *AccountView `json:"account,omitempty"`
	ApprovalURL string       `json:"approval_url,omitempty"`
	RedirectURL string       `json:"redirect_url,omitempty"`
	// GoogleKept: disconnected here, but Google did not confirm that it dropped
	// the grant.
	GoogleKept bool `json:"google_kept,omitempty"`
}

func (s *Server) apiRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET "+APIPrefix+"accounts", s.apiList)
	mux.HandleFunc("POST "+APIPrefix+"accounts/{id}/disable-send", s.apiDisableSend)
	mux.HandleFunc("POST "+APIPrefix+"accounts/{id}/enable-send", s.apiEnableSend)
	mux.HandleFunc("POST "+APIPrefix+"accounts/{id}/grant-calendar", s.apiGrantCalendar)
	mux.HandleFunc("POST "+APIPrefix+"accounts/{id}/disconnect", s.apiDisconnect)
	mux.HandleFunc("PATCH "+APIPrefix+"accounts/{id}/color", s.apiColor)
	mux.HandleFunc("PUT "+APIPrefix+"accounts/{id}/signature", s.apiSignature)
	mux.HandleFunc("PUT "+APIPrefix+"accounts/{id}/logo", s.apiSetLogo)
	mux.HandleFunc("DELETE "+APIPrefix+"accounts/{id}/logo", s.apiRemoveLogo)
	mux.HandleFunc("GET "+APIPrefix+"accounts/{id}/logo/{logo}", s.apiLogo)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeAPIError(w http.ResponseWriter, status int, code, msg string, action *Link) {
	writeJSON(w, status, APIError{Error: APIErrorBody{Code: code, Message: msg, Action: action}})
}

func (s *Server) apiOpFail(w http.ResponseWriter, oe *opErr) {
	if oe.cause != "" {
		s.d.Log.Error("connect api: "+oe.cause, "code", oe.code)
	}
	writeAPIError(w, oe.status, oe.code, oe.msg, nil)
}

// apiOwner authenticates an API request. A request without a live session gets
// 401 and the sign-in link; one whose revocation check cannot be answered gets
// 401 too (fail closed), never data.
func (s *Server) apiOwner(w http.ResponseWriter, r *http.Request) (string, bool) {
	owner, res := s.authenticate(w, r)
	switch res {
	case authOK:
		return owner, true
	case authUnreachable:
		writeAPIError(w, http.StatusUnauthorized, "session_unverifiable",
			"moose could not confirm you are still signed in, so it signed you out. Sign in again with your passkey. Nothing was changed.",
			&Link{Label: "Sign in", Href: LoginPath})
	case authSignOutPending:
		writeAPIError(w, http.StatusUnauthorized, "signout_pending",
			"Your sign-out did not finish. Open the accounts page to retry it.", &Link{Label: "Finish signing out", Href: PagePath})
	default:
		writeAPIError(w, http.StatusUnauthorized, "signed_out", "Your session ended. Sign in again with your passkey, then retry. Nothing was changed.",
			&Link{Label: "Sign in", Href: LoginPath})
	}
	return "", false
}

// apiMutation authenticates a mutation and checks the header CSRF token.
func (s *Server) apiMutation(w http.ResponseWriter, r *http.Request) (string, bool) {
	owner, ok := s.apiOwner(w, r)
	if !ok {
		return "", false
	}
	if !s.csrfHeaderOK(r) {
		writeAPIError(w, http.StatusForbidden, "csrf", "The request token was missing or did not match. Reload the page and try again.", nil)
		return "", false
	}
	return owner, true
}

func (s *Server) apiAccountFor(w http.ResponseWriter, r *http.Request, owner string) (store.Account, bool) {
	a, oe := s.lookupAccount(r.Context(), owner, r.PathValue("id"))
	if oe != nil {
		s.apiOpFail(w, oe)
		return store.Account{}, false
	}
	return a, true
}

// csrfToken returns the double-submit token, minting and setting it when the
// browser has none.
func (s *Server) csrfToken(w http.ResponseWriter, r *http.Request) string {
	csrf := randomToken(24)
	if c, err := r.Cookie(csrfCookie); err == nil && c.Value != "" {
		csrf = c.Value
	}
	s.setCSRF(w, csrf)
	return csrf
}

func (s *Server) apiList(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.apiOwner(w, r)
	if !ok {
		return
	}
	accts, err := s.d.Store.ListAccounts(r.Context(), owner)
	if err != nil {
		s.apiOpFail(w, internalErr("list accounts", err))
		return
	}
	s.applyEnables(r.Context(), accts)
	csrf := s.csrfToken(w, r)
	listed := store.Connected(accts)
	rs := rows(listed, s.d.Approver != nil, s.d.CalendarEnabled, s.adapters)
	resp := AccountsResponse{
		Accounts: s.accountViews(rs, listed), Catalog: s.adapters.Catalog(), CSRF: csrf,
		ApproverReady: s.d.Approver != nil, CalendarEnabled: s.d.CalendarEnabled,
		Summary: summary(rs), Notice: notice(r.URL.Query(), accts), NoticeBad: noticeBad(r.URL.Query(), accts),
	}
	for _, p := range palette.Presets {
		resp.Presets = append(resp.Presets, Preset{Name: p.Name, Hex: p.Hex, Ink: p.Ink})
	}
	if s.d.Approver == nil {
		resp.SendNote = "Every account is read-only for now. Turning on send with your passkey comes in a later update."
	}
	writeJSON(w, http.StatusOK, resp)
}

// accountViews turns rows() output into API accounts, in the same order.
func (s *Server) accountViews(rs []rowView, accts []store.Account) []AccountView {
	byID := make(map[string]store.Account, len(accts))
	for _, a := range accts {
		byID[a.ID] = a
	}
	cat := map[string]Entry{}
	for _, e := range s.adapters.Catalog() {
		cat[e.ID] = e
	}
	out := make([]AccountView, 0, len(rs))
	for _, rv := range rs {
		out = append(out, accountView(rv, byID[rv.ID], cat))
	}
	return out
}

// oneView is the API view of a single stored account.
func (s *Server) oneView(a store.Account) AccountView {
	rs := rows([]store.Account{a}, s.d.Approver != nil, s.d.CalendarEnabled, s.adapters)
	return s.accountViews(rs, []store.Account{a})[0]
}

func accountView(rv rowView, a store.Account, cat map[string]Entry) AccountView {
	look := palette.Resolve(a.Color, a.Pattern, a.ColorIndex)
	entry := cat[rv.Provider]
	v := AccountView{
		ID: rv.ID, Address: rv.Address, DisplayName: rv.DisplayName, Nickname: rv.Nickname,
		Provider: rv.Provider, Status: rv.Status, StatusLabel: rv.StatusLabel, Attention: rv.Attention, IsDefault: rv.IsDefault,
		Color: ColorView{
			Name: look.Name, Hex: look.Hex, Ink: look.Ink, Overlay: look.D.Overlay, Tint: look.D.Tint, TintDark: look.D.TintDark,
			Border: look.D.Border, Ring: look.D.Ring, Pattern: look.Pattern, Preset: palette.PresetIndex(look.Hex) >= 0,
		},
		Logo: a.LogoID, Signature: a.Signature, LastUsed: rv.LastSync, Problem: rv.Problem, LastError: rv.LastError,
		CanDisconnect: !rv.Disconnected, States: []string{}, Actions: []Action{},
	}
	if rv.CanReconnect {
		v.Actions = append(v.Actions, Action{ID: ActReconnect, Label: "Reconnect", Form: rv.ReconnectByForm})
	}
	if rv.CanRefreshConsent {
		v.Actions = append(v.Actions, Action{ID: ActRefreshConsent, Label: "Reconnect with " + rv.ProviderLabel})
	}
	off := rv.Status == store.StatusProviderDisabled
	if !off {
		if t := entry.TenantState(a.ProviderUID); t != "" {
			v.States = append(v.States, t)
		}
		if rv.NeedsReauth {
			if _, ok := entry.State(StateNeedsReauth); ok {
				v.States = append(v.States, StateNeedsReauth)
			}
		}
	}
	v.Services = a.ServiceNames()
	v.Capabilities = []CapabilityView{readCap(rv, off), sendCap(rv, a, entry, off), calendarCap(rv, entry, off)}
	if !off && v.Capabilities[1].State == "read_only" {
		if _, ok := entry.State(StateSendReadOnly); ok {
			v.States = append(v.States, StateSendReadOnly)
		}
	}
	return v
}

func providerOffCap(id, label string) CapabilityView {
	return CapabilityView{ID: id, State: "off", Summary: "Provider turned off", Note: label + " is turned off on this moose.", Actions: []Action{}}
}

func readCap(rv rowView, off bool) CapabilityView {
	if off {
		return providerOffCap(CapRead, rv.ProviderLabel)
	}
	state := map[string]string{
		store.StatusOK: "ok", store.StatusNeedsReauth: "needs_reconnect", store.StatusError: "error", store.StatusDisconnected: "off",
	}[rv.Status]
	if state == "" {
		state = "error"
	}
	return CapabilityView{ID: CapRead, State: state, Summary: rv.Access, Note: rv.Problem, Actions: []Action{}}
}

func sendCap(rv rowView, a store.Account, entry Entry, off bool) CapabilityView {
	if off {
		return providerOffCap(CapSend, rv.ProviderLabel)
	}
	c := CapabilityView{ID: CapSend, Actions: []Action{}}
	mode := entry.For(a.Caps).Send
	switch {
	case rv.SendEnabled:
		c.State, c.Summary = "on", "On"
		c.Actions = append(c.Actions, Action{ID: ActDisableSend, Label: "Turn off sending"})
	case mode == SendReadOnly:
		c.State, c.Summary, c.Note = "read_only", "Read only", rv.ReadOnlyNote
	case mode == SendUnsupported:
		c.State, c.Summary, c.Note = "unsupported", "Not available", rv.ProviderLabel+" accounts cannot send through moose."
	default:
		c.State, c.Summary = "off", "Off"
		c.Note = rv.SendScopeNote
		if rv.SendScopeNote != "" {
			// The row offers Reconnect while reading works; say why.
			c.Summary = "Needs permission"
		}
		if rv.CanEnableSend {
			c.Actions = append(c.Actions, Action{ID: ActEnableSend, Label: "Enable sending"})
		}
	}
	return c
}

func calendarCap(rv rowView, entry Entry, off bool) CapabilityView {
	if off {
		return providerOffCap(CapCalendar, rv.ProviderLabel)
	}
	c := CapabilityView{ID: CapCalendar, Actions: []Action{}}
	switch {
	case rv.Disconnected:
		c.State, c.Summary = "unavailable", "Disconnected"
	case !entry.Capabilities.Calendar:
		c.State, c.Summary, c.Note = "unsupported", "Not available", "Calendar is not available for "+rv.ProviderLabel+" accounts."
	case rv.Calendar == "":
		// Offered by the provider, switched off in this moose's config.
		c.State, c.Summary, c.Note = "unavailable", "Not turned on", "Calendar is not turned on for this moose."
	default:
		c.State = map[string]string{"Granted": "granted", "Partly granted": "partial", "Not granted": "not_granted", calendarNeedsReconnect: "needs_reconnect"}[rv.Calendar]
		c.Summary, c.Note = rv.Calendar, rv.CalendarNote
		if rv.CanGrantCalendar {
			c.Actions = append(c.Actions, Action{ID: ActGrantCalendar, Label: rv.GrantLabel})
		}
		if rv.Calendar == calendarNeedsReconnect {
			c.Actions = append(c.Actions, Action{ID: ActReconnect, Label: "Reconnect"})
		}
	}
	return c
}

// notice words the outcome a redirect carries in its query string.
func notice(q url.Values, accts []store.Account) string {
	for key, tmpl := range map[string]string{
		"connected": "Connected %s.", "reconnected": "Reconnected %s.", "sendoff": "Send is off for %s.",
		"disconnected": "Disconnected %s. Its tokens were deleted.",
		"granted":      "Calendar access granted for %s.",
	} {
		id := q.Get(key)
		if id == "" {
			continue
		}
		a, ok := findByID(accts, id)
		if !ok {
			continue
		}
		out := strings.Replace(tmpl, "%s", a.Address, 1)
		if key == "connected" || key == "reconnected" {
			if !hasMail(a) {
				out = calendarSentence(key, a.Address, q.Get("nomail"))
			} else {
				out += " " + sendingSentence(a)
			}
		}
		if key == "granted" && q.Get("partial") == "1" {
			out = "Only part of the calendar access was granted for " + a.Address + ". Use Grant missing calendar access to finish."
		}
		if key == "disconnected" && q.Get("access") == googleKept {
			out += " Google did not confirm that it removed moose's access. Remove it at myaccount.google.com/connections."
		}
		if key != "connected" && key != "reconnected" && key != "granted" {
			return out
		}
		if calendarRefused(a) {
			out = "Signed in to " + a.Address + ", but its calendar still refuses moose."
			if hasMail(a) {
				out += " Mail is not affected."
			}
			return out + " Reconnect to try again."
		}
		if q.Get("calendar") == calendarUnchecked {
			out += " The calendar could not be checked just now."
		}
		return out
	}
	return ""
}

// calendarRefused reports a calendar whose grant is complete but whose provider
// refuses calls.
func calendarRefused(a store.Account) bool {
	return calendarLine(a) == calendarNeedsReconnect
}

// calendarLine is the calendar value the page shows for a.
func calendarLine(a store.Account) string {
	v, _, _, _, _ := calendarView(a, false)
	return v
}

// noticeBad reports a banner that says a sign-in left the calendar refused, or
// that Google did not confirm a disconnect.
func noticeBad(q url.Values, accts []store.Account) bool {
	if _, ok := findByID(accts, q.Get("disconnected")); ok && q.Get("access") == googleKept {
		return true
	}
	for _, key := range []string{"connected", "reconnected", "granted"} {
		if a, ok := findByID(accts, q.Get(key)); ok && calendarRefused(a) {
			return true
		}
	}
	return false
}

func (s *Server) apiDisableSend(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.apiMutation(w, r)
	if !ok {
		return
	}
	a, ok := s.apiAccountFor(w, r, owner)
	if !ok {
		return
	}
	if oe := s.disableSendOp(r.Context(), owner, a); oe != nil {
		s.apiOpFail(w, oe)
		return
	}
	s.apiUpdated(w, r, owner, a.ID)
}

func (s *Server) apiDisconnect(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.apiMutation(w, r)
	if !ok {
		return
	}
	a, ok := s.apiAccountFor(w, r, owner)
	if !ok {
		return
	}
	var body struct {
		Confirm string `json:"confirm"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	kept, oe := s.disconnectOp(r.Context(), owner, a, body.Confirm)
	if oe != nil {
		s.apiOpFail(w, oe)
		return
	}
	s.apiAnswer(w, r, owner, a.ID, ActionResponse{GoogleKept: kept})
}

func (s *Server) apiEnableSend(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.apiMutation(w, r)
	if !ok {
		return
	}
	a, ok := s.apiAccountFor(w, r, owner)
	if !ok {
		return
	}
	dest, oe := s.enableSendOp(r.Context(), a)
	if oe != nil {
		s.apiOpFail(w, oe)
		return
	}
	if dest == "" {
		s.apiUpdated(w, r, owner, a.ID)
		return
	}
	writeJSON(w, http.StatusOK, ActionResponse{ApprovalURL: dest})
}

func (s *Server) apiGrantCalendar(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.apiMutation(w, r)
	if !ok {
		return
	}
	a, ok := s.apiAccountFor(w, r, owner)
	if !ok {
		return
	}
	dest, oe := s.grantCalendarOp(r.Context(), owner, a)
	if oe != nil {
		s.apiOpFail(w, oe)
		return
	}
	writeJSON(w, http.StatusOK, ActionResponse{RedirectURL: dest})
}

// apiColor sets an account's colour from a preset name or a #rrggbb hex. The
// pattern is never touched: it is assigned at creation and is the cue for
// readers who cannot tell the colours apart.
func (s *Server) apiColor(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.apiMutation(w, r)
	if !ok {
		return
	}
	a, ok := s.apiAccountFor(w, r, owner)
	if !ok {
		return
	}
	var body struct {
		Preset string `json:"preset"`
		Hex    string `json:"hex"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	var hex string
	switch {
	case body.Preset != "" && body.Hex != "":
		writeAPIError(w, http.StatusBadRequest, "invalid_color", "Send either a preset or a hex color, not both.", nil)
		return
	case body.Preset != "":
		for _, p := range palette.Presets {
			if strings.EqualFold(p.Name, body.Preset) {
				hex = p.Hex
			}
		}
		if hex == "" {
			writeAPIError(w, http.StatusBadRequest, "invalid_color", "That is not one of the preset colors.", nil)
			return
		}
	default:
		h, ok := palette.NormalizeHex(body.Hex)
		if !ok {
			writeAPIError(w, http.StatusBadRequest, "invalid_color", "Enter a color like #3A6EA5.", nil)
			return
		}
		hex = h
	}
	if err := s.d.Store.UpdateAccount(r.Context(), owner, a.ID, store.AccountPatch{Color: store.Ptr(hex)}); err != nil {
		s.apiOpFail(w, internalErr("set color", err))
		return
	}
	s.apiUpdated(w, r, owner, a.ID)
}

// apiSignature sets or clears an account's signature. The text is stored as
// plain text and escaped wherever it is rendered into HTML.
func (s *Server) apiSignature(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.apiMutation(w, r)
	if !ok {
		return
	}
	a, ok := s.apiAccountFor(w, r, owner)
	if !ok {
		return
	}
	var body struct {
		Signature *string `json:"signature"`
	}
	if !decodeBodyLimit(w, r, &body, signatureBodyLimit) {
		return
	}
	if body.Signature == nil {
		writeAPIError(w, http.StatusBadRequest, "bad_request", "Send the signature, or an empty one to remove it.", nil)
		return
	}
	sig, err := store.NormalizeSignature(*body.Signature)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_signature",
			fmt.Sprintf("Keep the signature to %d characters of plain text.", store.MaxSignatureRunes), nil)
		return
	}
	if err := s.d.Store.UpdateAccount(r.Context(), owner, a.ID, store.AccountPatch{Signature: store.Ptr(sig)}); err != nil {
		s.apiOpFail(w, internalErr("set signature", err))
		return
	}
	s.apiUpdated(w, r, owner, a.ID)
}

// signatureBodyLimit fits MaxSignatureRunes characters even when every one is
// JSON-escaped as \uXXXX.
const signatureBodyLimit = 16 << 10

// apiUpdated answers a mutation with the account as it is now.
func (s *Server) apiUpdated(w http.ResponseWriter, r *http.Request, owner, id string) {
	s.apiAnswer(w, r, owner, id, ActionResponse{})
}

// apiAnswer writes out with the account as it now stands.
func (s *Server) apiAnswer(w http.ResponseWriter, r *http.Request, owner, id string, out ActionResponse) {
	a, oe := s.lookupAccount(r.Context(), owner, id)
	if oe != nil {
		s.apiOpFail(w, oe)
		return
	}
	v := s.oneView(a)
	out.Account = &v
	writeJSON(w, http.StatusOK, out)
}

// decodeBody reads a small JSON object, refusing unknown shapes and large bodies.
func decodeBody(w http.ResponseWriter, r *http.Request, v any) bool {
	return decodeBodyLimit(w, r, v, 4096)
}

// decodeBodyLimit is decodeBody with a body cap of limit bytes.
func decodeBodyLimit(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	dec := json.NewDecoder(io.LimitReader(r.Body, limit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil && !errors.Is(err, io.EOF) {
		writeAPIError(w, http.StatusBadRequest, "bad_request", "The request body was not valid.", nil)
		return false
	}
	return true
}

// shellCSP is the shell's policy with form-action widened to the origins of the
// providers' authorization endpoints. Chrome applies form-action to the
// redirect a form post answers with, and Connect and Reconnect answer with a
// redirect to the provider, so 'self' alone would block them.
func (s *Server) shellCSP() string {
	var origins []string
	seen := map[string]bool{}
	for _, name := range s.order {
		ad, err := s.adapters.Get(name)
		if err != nil {
			continue
		}
		if s.adapters.isCredential(name) {
			continue
		}
		u, err := url.Parse(ad.OAuthConfig(nil).Endpoint.AuthURL)
		if err != nil || u.Scheme != "https" || u.Host == "" || seen[u.Host] {
			continue
		}
		seen[u.Host] = true
		origins = append(origins, u.Scheme+"://"+u.Host)
		if name == ProviderMicrosoft {
			// Reconnect's login_hint makes Microsoft redirect a personal account
			// straight on to its own sign-in host.
			origins = append(origins, "https://login.live.com")
		}
	}
	return webui.ShellCSPWithFormActions(origins...)
}
