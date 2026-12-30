package connect

import (
	"context"
	"fmt"
	"html/template"
	"net/http"
	"sort"
	"strings"

	"golang.org/x/oauth2"
	"google.golang.org/api/option"

	"github.com/change-fabric/moose/internal/accounts/palette"
	"github.com/change-fabric/moose/internal/accounts/scopes"
	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/email/gmail"
	"github.com/change-fabric/moose/internal/webui"
	"github.com/change-fabric/moose/internal/workspace/session"
)

// GmailProfile is the production ProfileFunc: it asks Gmail who the token
// belongs to. Extra options (an endpoint, in tests) are passed to the client.
func GmailProfile(extra ...option.ClientOption) ProfileFunc {
	return func(ctx context.Context, ts oauth2.TokenSource) (Profile, error) {
		c, err := gmail.New(ctx, append([]option.ClientOption{option.WithTokenSource(ts)}, extra...)...)
		if err != nil {
			return Profile{}, err
		}
		p, err := c.Profile(ctx)
		if err != nil {
			return Profile{}, err
		}
		return Profile{Address: p.Address, DisplayName: p.DisplayName, Caps: c.Capabilities()}, nil
	}
}

// SessionAuth authenticates requests by the shared workspace cookie (moose_ws).
// Every call checks the revocation row; a check that cannot be answered is not
// signed in. The legacy moose_session cookie is not read.
type SessionAuth struct {
	Guard *session.Guard
}

// Authenticate returns the owner of a live, unrevoked workspace session and
// renews the cookie on w when it is due. The error says why there is none.
func (a SessionAuth) Authenticate(w http.ResponseWriter, r *http.Request) (string, error) {
	if a.Guard == nil {
		return "", session.ErrNoSession
	}
	c, err := a.Guard.Authenticate(w, r)
	if err != nil {
		return "", err
	}
	return c.Owner, nil
}

// Owner is Authenticate without a response to renew the cookie on.
func (a SessionAuth) Owner(r *http.Request) (string, bool) {
	owner, err := a.Authenticate(nil, r)
	return owner, err == nil
}

// StaticOwner authenticates every request as one owner. Dev only.
type StaticOwner string

func (o StaticOwner) Owner(*http.Request) (string, bool) { return string(o), o != "" }

type rowView struct {
	ID, Address, DisplayName string
	// Provider is the route segment (google, microsoft); ProviderLabel the badge text.
	Provider, ProviderLabel string
	// ReadOnlyNote says why sending cannot be turned on, when it cannot.
	ReadOnlyNote                          string
	Initial                               string
	ColorName, Hex, Ink, Overlay, Pattern string
	Groups                                string
	Status, StatusLabel                   string
	LastSync                              string
	SendEnabled, IsDefault                bool
	NeedsReauth, Disconnected             bool
	CanReconnect, CanEnableSend           bool
	// ReconnectByForm marks a Reconnect that reopens the provider's connect
	// form for the same address, for a provider with no OAuth redirect.
	ReconnectByForm bool
	// CanRefreshConsent offers a quiet "Reconnect with Google" link on a
	// healthy account, so consent can be redone even when a failure was never
	// recorded on the account.
	CanRefreshConsent bool
	// SendScopeNote asks for a reconnect when the mail grant lacks send permission.
	SendScopeNote string
	// Problem is LastError in plain language; LastError stays as the raw code.
	Problem, LastError string
	// Nickname titles the card when it says more than the address.
	Nickname string
	// Access, Send and Calendar are the card's facts, each a short value with a
	// tone (ok, bad or off) that only reinforces the words. Calendar is empty
	// when calendar is not offered; CalendarNote adds what is missing.
	Access, AccessTone     string
	Send, SendTone         string
	Calendar, CalendarTone string
	CalendarNote           string
	// Attention marks a card whose account needs the owner to act.
	Attention bool
	// CanGrantCalendar shows the Grant calendar button, labelled GrantLabel.
	CanGrantCalendar bool
	GrantLabel       string
}

// calendarView describes an account's calendar grant for the page.
func calendarView(a store.Account, usable bool) (value, tone, note, label string, can bool) {
	grant, has := a.Services[store.ServiceCalendar]
	if !has || len(grant.Scopes) == 0 {
		return "Not granted", "off", "", "Grant calendar", usable
	}
	if missing := scopes.Missing(accountProvider(a), store.ServiceCalendar, a.ProviderUID, grant.Scopes); len(missing) > 0 {
		return "Partly granted", "bad", "Calendar is partly granted, missing " + strings.Join(missing, ", ") + ".", "Grant missing calendar access", usable
	}
	if a.ServiceError(store.ServiceCalendar) != "" {
		note = "The provider refused moose access to this calendar. Reconnect and allow the calendar permissions to fix it."
		if hasMail(a) {
			note += " Mail is not affected."
		}
		return calendarNeedsReconnect, "bad", note, "", false
	}
	return "Granted", "ok", "", "", false
}

// calendarNeedsReconnect is the calendar line of an account whose grant is on
// record but whose provider refuses calendar calls. Reconnect asks for mail and
// calendar together, so fixing one cannot drop the other.
const calendarNeedsReconnect = "Needs reconnect"

// providerView is one Connect button and its help paragraph.
type providerView struct{ Name, Label, Help string }

type pageView struct {
	CSRF      string
	Providers []providerView
	Rows      []rowView
	Notice    string
	// Summary counts the accounts by what they can do.
	Summary string
	// SendNote explains why Enable send is unavailable, when it is.
	SendNote string
}

var statusLabels = map[string]string{
	store.StatusOK:           "Working",
	store.StatusNeedsReauth:  "Needs reconnect",
	store.StatusError:        "Error",
	store.StatusDisconnected: "Disconnected",
	// Shown for an account whose provider is switched off in config.
	store.StatusProviderDisabled: "Provider turned off",
}

// rows builds the view rows. Accounts that need reauthorization sort first;
// the rest keep connect order.
func rows(accts []store.Account, approverReady, calendarEnabled bool, reg *Registry) []rowView {
	out := make([]rowView, 0, len(accts))
	for _, a := range accts {
		prov := accountProvider(a)
		_, err := reg.Get(prov)
		off := err != nil && a.Status != store.StatusDisconnected
		// A form-connected account has no OAuth redirect to send the owner to;
		// its Reconnect reopens the connect form for the same address.
		byForm := reg.isCredential(prov)
		if off {
			a.Status = store.StatusProviderDisabled
		}
		c := palette.Resolve(a.Color, a.Pattern, a.ColorIndex)
		label := statusLabels[a.Status]
		if label == "" {
			label = a.Status
		}
		last := "Not used by Claude yet"
		if a.LastSyncAt != nil {
			last = "Last used by Claude " + a.LastSyncAt.UTC().Format("Jan 2, 15:04 UTC")
		}
		nick := a.Nickname
		if strings.EqualFold(strings.TrimSpace(nick), a.Address) {
			nick = ""
		}
		accessTone := "bad"
		switch a.Status {
		case store.StatusOK:
			accessTone = "ok"
		case store.StatusDisconnected, store.StatusProviderDisabled:
			accessTone = "off"
		}
		if !off && store.Failing(a) {
			// Stored ok so calls keep trying it, but its last call failed.
			label, accessTone = statusLabels[store.StatusError], "bad"
		}
		sendValue, sendTone := "Off", "off"
		if a.SendEnabled {
			sendValue, sendTone = "On", "ok"
		}
		out = append(out, rowView{
			ID: a.ID, Initial: initial(a.Address), Address: a.Address, DisplayName: a.DisplayName, Nickname: nick,
			Provider: prov, ProviderLabel: providerLabel(reg, prov),
			ColorName: c.Name, Hex: c.Hex, Ink: c.Ink, Overlay: c.D.Overlay, Pattern: c.Pattern,
			Groups: strings.Join(a.Groups, ", "), Status: a.Status, StatusLabel: label, LastSync: last,
			SendEnabled: a.SendEnabled, IsDefault: a.IsDefault,
			NeedsReauth:  a.Status == store.StatusNeedsReauth,
			Disconnected: a.Status == store.StatusDisconnected,
			// Reconnect is offered only when it fixes something: lost access, a
			// disconnected account, or a Google grant missing send permission.
			// Tool calls mark an account needs_reauth on any auth failure.
			CanReconnect:      !off && needsReconnect(a),
			ReconnectByForm:   byForm,
			CanRefreshConsent: !off && !byForm && !needsReconnect(a),
			CanEnableSend:     !a.SendEnabled && a.Status == store.StatusOK && approverReady && !a.Caps.ReadOnly && !lacksCompose(a) && hasMail(a),
			LastError:         a.LastError,
			Problem:           problemFor(a.LastError, prov, providerLabel(reg, prov), byForm),
			Access:            label, AccessTone: accessTone,
			Send: sendValue, SendTone: sendTone,
			Attention: accessTone == "bad",
		})
		if calendarEnabled && a.Status != store.StatusDisconnected {
			rv := &out[len(out)-1]
			rv.Calendar, rv.CalendarTone, rv.CalendarNote, rv.GrantLabel, rv.CanGrantCalendar = calendarView(a, !off && a.Status == store.StatusOK)
			if rv.Calendar == calendarNeedsReconnect {
				rv.CanReconnect, rv.CanRefreshConsent, rv.Attention = true, false, true
				if rv.AccessTone == "ok" {
					rv.StatusLabel = "Calendar needs reconnect"
				}
				if !hasMail(a) {
					// Calendar is all this account has, so nothing about it works.
					rv.Access, rv.AccessTone = calendarNeedsReconnect, "bad"
				}
			}
		}
		if !a.SendEnabled && a.Status == store.StatusOK && !a.Caps.ReadOnly && lacksCompose(a) {
			out[len(out)-1].SendScopeNote = "Reconnect to grant send permission"
		}
		if a.Caps.ReadOnly {
			out[len(out)-1].ReadOnlyNote = "Read-only: sending is not available for " + providerLabel(reg, prov) + " accounts yet."
		}
	}
	// accts arrive in connect order and the sort is stable.
	sort.SliceStable(out, func(i, j int) bool { return out[i].NeedsReauth && !out[j].NeedsReauth })
	return out
}

// sendingSentence states the account's real sending state for the banner.
func sendingSentence(a store.Account) string {
	if a.SendEnabled {
		return "Sending is on."
	}
	return "Sending is off; turn it on below, approved on your phone."
}

// calendarSentence is the banner for an account connected without mail. why is
// one of the noMail reasons; any other value adds nothing.
func calendarSentence(key, address, why string) string {
	out := "Connected the calendar for " + address + "."
	if key == "reconnected" {
		out = "Reconnected the calendar for " + address + "."
	}
	switch why {
	case noMailNoGmail:
		out += " This account has no Gmail."
	case noMailDeclined:
		out += " Mail was not allowed, so moose cannot read it."
	}
	return out
}

// summary counts the rows by what they can do, for the page header.
func summary(rs []rowView) string {
	if len(rs) == 0 {
		return ""
	}
	sending, attention := 0, 0
	for _, r := range rs {
		if r.SendEnabled {
			sending++
		}
		if r.Attention {
			attention++
		}
	}
	noun := "accounts"
	if len(rs) == 1 {
		noun = "account"
	}
	out := fmt.Sprintf("%d %s, %d can send", len(rs), noun, sending)
	switch {
	case attention == 1:
		out += ", 1 needs attention"
	case attention > 1:
		out += fmt.Sprintf(", %d need attention", attention)
	}
	return out + "."
}

// problemText turns a stored error code into a sentence for the owner. The
// raw code is still shown, muted, as a detail.
func problemText(code, label string) string {
	switch code {
	case "":
		return ""
	case "invalid_grant", "provider_auth_failed", "token_revoked", "unauthorized":
		return "moose lost access to this account. Reconnect with " + label + " to restore it."
	case store.FailNoMailbox:
		return label + " signed this account in but has no mailbox for it. On a work account, the tenant admin must assign an Exchange Online licence."
	case store.FailProviderError:
		return label + " returned an error on the last call. It clears when a call works."
	}
	return "Something went wrong with this account. Reconnect with " + label + " to fix it."
}

// problemFor is problemText for an account's provider. One that connects by
// form names the password its Reconnect form asks for: for Proton that is the
// Bridge password, which owners confuse with their Proton password.
func problemFor(code, prov, label string, byForm bool) string {
	if code == store.FailNoMailbox && prov == ProviderGoogle {
		return "Google signed this account in but has no mailbox for it. Press Connect and choose Google to keep only its calendar. On a work account, the Workspace admin can turn Gmail on."
	}
	if byForm && code != "" && code != store.FailProviderError {
		if prov == ProviderProton {
			return "moose cannot log in to Proton Mail Bridge for this address. Reconnect with the password Bridge shows for it, not your Proton password."
		}
		return "moose cannot log in to this mailbox. Reconnect with its current password to restore it."
	}
	return problemText(code, label)
}

// needsReconnect reports an account that Reconnect would fix: lost access,
// disconnected, or a Google grant missing send permission.
func needsReconnect(a store.Account) bool {
	return a.Status == store.StatusNeedsReauth || a.Status == store.StatusDisconnected || lacksCompose(a)
}

// lacksCompose reports a Google account whose mail grant does not include
// gmail.compose, which drafting and sending need.
func lacksCompose(a store.Account) bool {
	if accountProvider(a) != ProviderGoogle || !hasMail(a) {
		// An account with no mail grant has no send permission to lack.
		return false
	}
	granted := a.Scopes
	if g, ok := a.Services[store.ServiceMail]; ok {
		granted = g.Scopes
	}
	for _, sc := range granted {
		if sc == ScopeCompose {
			return false
		}
	}
	return true
}

// initial is the monogram: the address's first character, upper-cased.
func initial(text string) string {
	for _, r := range text {
		return strings.ToUpper(string(r))
	}
	return "?"
}

func (s *Server) page(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.owner(w, r)
	if !ok {
		return
	}
	csrf := s.csrfToken(w, r)
	if s.shell != nil {
		// The workspace loads its data from the JSON API.
		s.shell.ServeHTTP(w, r)
		return
	}
	accts, err := s.d.Store.ListAccounts(r.Context(), owner)
	if err != nil {
		s.internal(w, "list accounts", err)
		return
	}
	s.applyEnables(r.Context(), accts)
	v := pageView{CSRF: csrf, Rows: rows(store.Connected(accts), s.d.Approver != nil, s.d.CalendarEnabled, s.adapters)}
	v.Summary = summary(v.Rows)
	for _, name := range s.order {
		if name == ProviderGoogleCalendar {
			continue // reached through Google, never picked
		}
		if ad, err := s.adapters.Get(name); err == nil {
			help := ad.Help()
			if e, ok := s.adapters.CatalogEntry(name); ok {
				for _, st := range e.States {
					if st.Kind == StateAuth {
						help += " " + st.Title + ". " + st.Help
					}
				}
			}
			v.Providers = append(v.Providers, providerView{Name: name, Label: ad.Label(), Help: help})
		}
	}
	if s.d.Approver == nil {
		v.SendNote = "Every account is read-only for now. Turning on send with your passkey comes in a later update."
	}
	v.Notice = notice(r.URL.Query(), accts)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := pageTmpl.Execute(w, v); err != nil {
		s.d.Log.Warn("connect: render page", "err", err.Error())
	}
}

func (s *Server) fail(w http.ResponseWriter, code int, title, msg string) {
	s.failWith(w, code, title, msg, PagePath, "Back to accounts")
}

// failWith renders an error page with a single action link.
func (s *Server) failWith(w http.ResponseWriter, code int, title, msg, href, label string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	_ = errTmpl.Execute(w, map[string]any{"Title": title, "Message": msg, "Href": href, "Label": label})
}

func (s *Server) internal(w http.ResponseWriter, what string, err error) {
	s.d.Log.Error("connect: "+what, "err", err.Error())
	s.fail(w, http.StatusInternalServerError, "Something went wrong", "The request could not be completed. Nothing was changed that you need to undo; try again.")
}

// css is the shared webui modules plus the account card: swatch, the fact
// strip, the action bar and the typed disconnect confirmation.
var css = webui.Tokens + webui.Base + `
.top{display:flex;flex-wrap:wrap;gap:1rem;align-items:center;justify-content:space-between;margin-bottom:1.5rem}
.top h1{margin:0;font-size:1.728rem}
.top p{margin:.25rem 0 0}
form{margin:0}
ul.accts{list-style:none;margin:0;padding:0;display:grid;gap:1rem}
ul.accts .card{margin:0;padding:0;overflow:hidden}
ul.accts .card.attn{border-color:var(--error);border-left-width:.25rem}
.swatch{display:inline-grid;place-items:center;flex:none;width:2.75rem;height:2.75rem;border-radius:50%;font-weight:700;font-size:1.2rem;border:1px solid var(--border)}
` + palette.PatternCSS(".pat-", "--pat") + `.badge{display:inline-block;padding:0 .5rem;border:1px solid var(--control-edge);border-radius:1rem;font-size:.833rem;font-weight:400;color:var(--muted);vertical-align:.1rem;font-family:var(--font)}
.notice{border-color:var(--success);color:var(--success);font-weight:600}
.err{color:var(--error);font-weight:600;margin:0}
details.help{margin:1rem 0}
details.help>summary{display:inline-flex;align-items:center;min-height:var(--target);cursor:pointer;color:var(--accent)}
details.help p{margin:0 0 .5rem;color:var(--muted)}
.head{display:flex;gap:1rem;align-items:center;padding:1rem}
.ident{min-width:0;flex:1}
.ident h2{margin:0;font-size:1.2rem;overflow-wrap:anywhere}
.ident h2.mono{font-size:1rem}
.ident .addr{margin:0;color:var(--muted);font-family:var(--mono);font-size:.833rem;overflow-wrap:anywhere}
.facts{display:grid;grid-template-columns:repeat(auto-fit,minmax(5.5rem,1fr));gap:0;margin:0;border-top:1px solid var(--border);border-bottom:1px solid var(--border)}
.facts>div{padding:.5rem 1rem}
.facts>div+div{border-left:1px solid var(--border)}
.facts dt{font-size:.833rem;color:var(--muted);margin:0}
.facts dd{font-weight:600;display:flex;align-items:center;gap:.5rem;white-space:nowrap}
.facts dd::before{content:"";flex:none;width:.5rem;height:.5rem;border-radius:50%;border:1px solid currentColor}
.facts dd.ok::before{background:var(--success);border-color:var(--success)}
.facts dd.bad{color:var(--error)}.facts dd.bad::before{background:var(--error)}
.facts dd.off{color:var(--muted)}
.more{padding:.5rem 1rem 0;display:grid;gap:.25rem}
.meta{color:var(--muted);font-size:.833rem}
.bar{display:flex;flex-wrap:wrap;gap:.5rem;justify-content:space-between;align-items:flex-start;padding:1rem}
.group{display:flex;flex-wrap:wrap;gap:.5rem}
.bar{justify-content:flex-end}.bar>.group{margin-right:auto}.bar>.group:has(form){flex-basis:100%}
button.quiet{background:none;border-color:transparent;color:var(--accent);font-weight:600}
details.danger-zone>summary{list-style:none;display:inline-flex;align-items:center;min-height:var(--target);padding:.5rem 1rem;border:1px solid transparent;border-radius:var(--radius);color:var(--error);font-weight:600;cursor:pointer}
details.danger-zone>summary::-webkit-details-marker{display:none}
details.danger-zone[open]{flex-basis:100%}
details.danger-zone[open]>summary{color:var(--ink);border-color:var(--control-edge)}
details.danger-zone .opened,details.danger-zone[open] .closed{display:none}
details.danger-zone[open] .opened{display:inline}
.confirm{margin:.5rem 0 0;padding:1rem;border-color:var(--error)}
.confirm p{color:var(--error);margin-top:0}
.confirm form{display:flex;flex-wrap:wrap;gap:.5rem;align-items:center}
.confirm label{flex-basis:100%}
.confirm input{flex:1 1 12rem;min-width:0;min-height:var(--target);padding:0 .5rem;font:inherit;border:1px solid var(--control-edge);border-radius:var(--radius);background:var(--surface);color:var(--ink)}
.confirm button.danger{background:var(--error);color:var(--surface)}
.empty{text-align:center;padding:1.5rem 1rem}
.glance{padding:.5rem 1rem}
.glance table{width:100%;border-collapse:collapse}
.glance th,.glance td{text-align:left;padding:.5rem .5rem .5rem 0;border-top:1px solid var(--border);overflow-wrap:anywhere}
.glance thead th{border-top:0;font-size:.833rem;font-weight:400;color:var(--muted)}
.glance a{display:inline-flex;align-items:center;min-height:1.5rem}
.glance td{font-weight:600}.glance td.bad{color:var(--error)}.glance td.off{color:var(--muted)}
ul.accts .card{scroll-margin-top:1rem}
.empty h2{margin-top:0}
@media (max-width:30rem){.facts>div{padding:.5rem}.facts>div:first-child{padding-left:1rem}.facts dd{white-space:normal;font-size:.833rem}.top>.group,.top form,.top button{width:100%}.bar>.group{flex:1 1 100%}.bar>.group form{flex:1 1 auto}.bar>.group button{width:100%}}
`

var pageTmpl = template.Must(template.New("page").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>moose accounts</title><style>` + css + `</style></head>
<body><main>
<header class="top">
 <div><h1>Connected accounts</h1>
 <p class="note">{{if .Summary}}{{.Summary}}{{else}}The mail accounts Claude can reach through moose.{{end}}</p></div>
 <div class="group">{{range .Providers}}<form method="post" action="/connect/{{.Name}}/start"><input type="hidden" name="csrf" value="{{$.CSRF}}"><button class="primary" type="submit">Connect {{.Label}} account</button></form>{{end}}<form method="post" action="/connect/signout"><input type="hidden" name="csrf" value="{{$.CSRF}}"><button type="submit" id="signout">Sign out</button></form></div>
</header>
{{if .Notice}}<p class="card notice" role="status">{{.Notice}}</p>{{end}}
{{if .SendNote}}<p class="note">{{.SendNote}}</p>{{end}}
{{if gt (len .Rows) 1}}<nav class="card glance" aria-label="Accounts at a glance"><table><thead><tr><th scope="col">Account</th><th scope="col">Access</th><th scope="col">Sending</th></tr></thead><tbody>
{{range .Rows}}<tr><th scope="row"><a href="#a-{{.ID}}">{{if .Nickname}}{{.Nickname}}{{else}}{{.Address}}{{end}}</a></th><td class="{{.AccessTone}}">{{.Access}}</td><td class="{{.SendTone}}">{{.Send}}</td></tr>
{{end}}</tbody></table></nav>{{end}}
{{if .Rows}}<ul class="accts">
{{range .Rows}}<li class="card{{if .Attention}} attn{{end}}" id="a-{{.ID}}"><section aria-labelledby="n-{{.ID}}">
 <div class="head">
  <span class="swatch pat-{{.Pattern}}" style="background-color:{{.Hex}};color:{{.Ink}};--pat:{{.Overlay}}" role="img" aria-label="Colour {{.ColorName}}" title="{{.ColorName}}">{{.Initial}}</span>
  <div class="ident">
   {{if .Nickname}}<h2 id="n-{{.ID}}">{{.Nickname}} <span class="badge">{{.ProviderLabel}}</span></h2>
   <p class="addr">{{.Address}}</p>{{else}}<h2 class="mono" id="n-{{.ID}}">{{.Address}} <span class="badge">{{.ProviderLabel}}</span></h2>{{end}}
  </div>
 </div>
 <dl class="facts">
  <div><dt>Access</dt><dd class="{{.AccessTone}}">{{.Access}}</dd></div>
  <div><dt>Sending</dt><dd class="{{.SendTone}}">{{.Send}}</dd></div>
  {{if .Calendar}}<div><dt>Calendar</dt><dd class="{{.CalendarTone}}">{{.Calendar}}</dd></div>{{end}}
 </dl>
 <div class="more">{{if .Problem}}<p class="err">{{.Problem}}</p><div class="meta">Details: {{.LastError}}</div>{{end}}{{if .ReadOnlyNote}}<div class="meta">{{.ReadOnlyNote}}</div>{{end}}{{if .SendScopeNote}}<div class="meta">{{.SendScopeNote}}</div>{{end}}{{if .CalendarNote}}<div class="meta">{{.CalendarNote}}</div>{{end}}
  <div class="meta">{{.LastSync}} &middot; {{if .IsDefault}}Default &middot; {{end}}{{.ColorName}}{{if .DisplayName}} &middot; {{.DisplayName}}{{end}}{{if .Groups}} &middot; {{.Groups}}{{end}}</div></div>
 <div class="bar">
  <div class="group">
   {{if and .CanReconnect (not .ReconnectByForm)}}<form method="post" action="/connect/{{.Provider}}/start"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="account_id" value="{{.ID}}"><button class="primary" type="submit">Reconnect</button></form>{{end}}
   {{if .CanEnableSend}}<form method="post" action="/connect/accounts/{{.ID}}/enable-send"><input type="hidden" name="csrf" value="{{$.CSRF}}"><button type="submit">Enable sending</button></form>{{end}}
   {{if .CanGrantCalendar}}<form method="post" action="/connect/accounts/{{.ID}}/grant-calendar"><input type="hidden" name="csrf" value="{{$.CSRF}}"><button type="submit">{{.GrantLabel}}</button></form>{{end}}
   {{if .SendEnabled}}<form method="post" action="/connect/accounts/{{.ID}}/disable-send"><input type="hidden" name="csrf" value="{{$.CSRF}}"><button type="submit">Turn off sending</button></form>{{end}}
  </div>
  {{if .CanRefreshConsent}}<form method="post" action="/connect/{{.Provider}}/start"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="account_id" value="{{.ID}}"><button class="quiet" type="submit">Reconnect with {{.ProviderLabel}}</button></form>{{end}}
  {{if not .Disconnected}}<details class="danger-zone"><summary><span class="closed">Disconnect</span><span class="opened">Cancel</span></summary>
   <div class="card confirm">
   <p>This deletes the stored {{.ProviderLabel}} tokens for <b>{{.Address}}</b>{{if eq .ProviderLabel "Google"}} and removes moose's access at Google{{end}}. Claude loses access until you connect it again.</p>
   <form method="post" action="/connect/accounts/{{.ID}}/disconnect"><input type="hidden" name="csrf" value="{{$.CSRF}}">
    <label for="c-{{.ID}}">Type <b>{{.Address}}</b> to confirm</label>
    <input type="text" id="c-{{.ID}}" name="confirm" autocomplete="off" spellcheck="false" autocapitalize="off" required>
    <button class="danger" type="submit">Disconnect account</button></form>
   </div>
  </details>{{end}}
 </div>
</section></li>{{end}}
</ul>{{else}}<div class="card empty"><h2>No accounts yet</h2><p class="note">Connect a mail account so Claude can read it. Sending stays off until you turn it on and approve with your passkey.</p></div>{{end}}
<details class="help"><summary>What happens when I connect?</summary>
 {{range .Providers}}<p><b>{{.Label}}.</b> {{.Help}}</p>{{end}}
</details>
</main></body></html>`))

// setCSRF sets the double-submit cookie. It is Path=/ so the workspace JSON APIs
// under /approve see it too, and the old Path=/connect/ cookie is expired so the
// two never disagree.
func (s *Server) setCSRF(w http.ResponseWriter, value string) {
	http.SetCookie(w, s.cookie(csrfCookie, "", -1, http.SameSiteStrictMode))
	c := s.cookie(csrfCookie, value, 3600, http.SameSiteStrictMode)
	c.Path = "/"
	http.SetCookie(w, c)
}

var notFinishedTmpl = template.Must(template.New("notfinished").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Sign-out not finished</title><style>` + css + `</style></head>
<body><main><h1>Sign-out not finished</h1>
<p role="alert">moose could not record your sign-out, so it is not complete. This browser is already treated as signed out, and moose will keep retrying. Press Retry to try now.</p>
<form method="post" action="{{.Action}}"><input type="hidden" name="csrf" value="{{.CSRF}}"><button class="primary" type="submit">Retry sign out</button></form>
</main></body></html>`))

var errTmpl = template.Must(template.New("err").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>{{.Title}}</title><style>` + css + `</style></head>
<body><main><h1>{{.Title}}</h1><p role="alert">{{.Message}}</p><p><a class="btn primary" href="{{.Href}}">{{.Label}}</a></p></main></body></html>`))
