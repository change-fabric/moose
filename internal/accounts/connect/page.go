package connect

import (
	"context"
	"html/template"
	"net/http"
	"sort"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"google.golang.org/api/option"

	"github.com/change-fabric/moose/internal/accounts/palette"
	"github.com/change-fabric/moose/internal/accounts/scopes"
	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/email/gmail"
	"github.com/change-fabric/moose/internal/webui"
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

// SessionAuth authenticates requests by the dashboard session cookie the
// approver sets after a passkey login.
type SessionAuth struct {
	Store store.Store
	Now   func() time.Time
}

// Owner returns the owner of a live, unrevoked dashboard session.
func (a SessionAuth) Owner(r *http.Request) (string, bool) {
	c, err := r.Cookie(SessionCookie)
	if err != nil || c.Value == "" {
		return "", false
	}
	sess, err := a.Store.GetSession(r.Context(), store.HashSecret(c.Value))
	if err != nil || sess.Kind != store.SessionDashboard || sess.Revoked {
		return "", false
	}
	now := time.Now
	if a.Now != nil {
		now = a.Now
	}
	if !now().Before(sess.Expires) {
		return "", false
	}
	return sess.Owner, true
}

// StaticOwner authenticates every request as one owner. Dev only.
type StaticOwner string

func (o StaticOwner) Owner(*http.Request) (string, bool) { return string(o), o != "" }

type rowView struct {
	ID, Address, DisplayName string
	// Provider is the route segment (google, microsoft); ProviderLabel the badge text.
	Provider, ProviderLabel string
	// ReadOnlyNote says why sending cannot be turned on, when it cannot.
	ReadOnlyNote                 string
	Initial                      string
	ColorName, Hex, Ink, Pattern string
	Groups                       string
	Status, StatusLabel          string
	LastSync                     string
	SendEnabled, IsDefault       bool
	NeedsReauth, Disconnected    bool
	CanReconnect, CanEnableSend  bool
	// CanRefreshConsent offers a quiet "Reconnect with Google" link on a
	// healthy account, so consent can be redone even when a failure was never
	// recorded on the account.
	CanRefreshConsent bool
	// SendScopeNote asks for a reconnect when the mail grant lacks send permission.
	SendScopeNote string
	// Problem is LastError in plain language; LastError stays as the raw code.
	Problem, LastError string
	// AccessLine and SendLine are the card's two headline facts.
	AccessLine, SendLine string
	// CalendarLine says where the calendar grant stands; it is empty when
	// calendar is not offered. CanGrantCalendar shows the Grant calendar button,
	// labelled GrantLabel.
	CalendarLine     string
	CanGrantCalendar bool
	GrantLabel       string
}

// calendarView describes an account's calendar grant for the page.
func calendarView(a store.Account, usable bool) (line, label string, can bool) {
	grant, has := a.Services[store.ServiceCalendar]
	if !has || len(grant.Scopes) == 0 {
		return "Calendar: not granted", "Grant calendar", usable
	}
	if missing := scopes.Missing(accountProvider(a), store.ServiceCalendar, a.ProviderUID, grant.Scopes); len(missing) > 0 {
		return "Calendar: partly granted, missing " + strings.Join(missing, ", "), "Grant missing calendar access", usable
	}
	return "Calendar: granted", "", false
}

// providerView is one Connect button and its help paragraph.
type providerView struct{ Name, Label, Help string }

type pageView struct {
	CSRF      string
	Providers []providerView
	Rows      []rowView
	Notice    string
	// SendNote explains why Enable send is unavailable, when it is.
	SendNote string
}

var statusLabels = map[string]string{
	store.StatusOK:           "verified",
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
		if off {
			a.Status = store.StatusProviderDisabled
		}
		c := palette.At(a.ColorIndex)
		label := statusLabels[a.Status]
		if label == "" {
			label = a.Status
		}
		last := "Not used by Claude yet"
		if a.LastSyncAt != nil {
			last = "Last used by Claude " + a.LastSyncAt.UTC().Format("Jan 2, 15:04 UTC")
		}
		out = append(out, rowView{
			ID: a.ID, Initial: initial(a.Address), Address: a.Address, DisplayName: a.DisplayName,
			Provider: prov, ProviderLabel: providerLabel(reg, prov),
			ColorName: c.Name, Hex: c.Hex, Ink: c.Ink, Pattern: palette.Pattern(a.ColorIndex),
			Groups: strings.Join(a.Groups, ", "), Status: a.Status, StatusLabel: label, LastSync: last,
			SendEnabled: a.SendEnabled, IsDefault: a.IsDefault,
			NeedsReauth:  a.Status == store.StatusNeedsReauth,
			Disconnected: a.Status == store.StatusDisconnected,
			// Reconnect is offered only when it fixes something: lost access, a
			// disconnected account, or a Google grant missing send permission.
			// Tool calls mark an account needs_reauth on any auth failure.
			CanReconnect:      !off && needsReconnect(a),
			CanRefreshConsent: !off && !needsReconnect(a),
			CanEnableSend:     !a.SendEnabled && a.Status == store.StatusOK && approverReady && !a.Caps.ReadOnly && !lacksCompose(a),
			LastError:         a.LastError,
			Problem:           problemText(a.LastError, providerLabel(reg, prov)),
			AccessLine:        "Access: " + label,
			SendLine:          sendLine(a),
		})
		if calendarEnabled && a.Status != store.StatusDisconnected {
			rv := &out[len(out)-1]
			rv.CalendarLine, rv.GrantLabel, rv.CanGrantCalendar = calendarView(a, !off && a.Status == store.StatusOK)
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

// sendLine is the card's sending headline.
func sendLine(a store.Account) string {
	if a.SendEnabled {
		return "Sending: on"
	}
	return "Sending: off (read-only)"
}

// problemText turns a stored error code into a sentence for the owner. The
// raw code is still shown, muted, as a detail.
func problemText(code, label string) string {
	switch code {
	case "":
		return ""
	case "invalid_grant", "provider_auth_failed", "token_revoked", "unauthorized":
		return "moose lost access to this account. Reconnect with " + label + " to restore it."
	}
	return "Something went wrong with this account. Reconnect with " + label + " to fix it."
}

// needsReconnect reports an account that Reconnect would fix: lost access,
// disconnected, or a Google grant missing send permission.
func needsReconnect(a store.Account) bool {
	return a.Status == store.StatusNeedsReauth || a.Status == store.StatusDisconnected || lacksCompose(a)
}

// lacksCompose reports a Google account whose mail grant does not include
// gmail.compose, which drafting and sending need.
func lacksCompose(a store.Account) bool {
	if accountProvider(a) != ProviderGoogle {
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
	accts, err := s.d.Store.ListAccounts(r.Context(), owner)
	if err != nil {
		s.internal(w, "list accounts", err)
		return
	}
	csrf := randomToken(24)
	if c, err := r.Cookie(csrfCookie); err == nil && c.Value != "" {
		csrf = c.Value
	}
	http.SetCookie(w, s.cookie(csrfCookie, csrf, 3600, http.SameSiteStrictMode))
	v := pageView{CSRF: csrf, Rows: rows(accts, s.d.Approver != nil, s.d.CalendarEnabled, s.adapters)}
	for _, name := range s.order {
		if ad, err := s.adapters.Get(name); err == nil {
			v.Providers = append(v.Providers, providerView{Name: name, Label: ad.Label(), Help: ad.Help()})
		}
	}
	if s.d.Approver == nil {
		v.SendNote = "Every account is read-only for now. Turning on send with your passkey comes in a later update."
	}
	q := r.URL.Query()
	for key, tmpl := range map[string]string{
		"connected": "Connected %s.", "reconnected": "Reconnected %s.", "sendoff": "Send is off for %s.",
		"disconnected": "Disconnected %s. Its tokens were deleted.",
		"granted":      "Calendar access granted for %s.",
	} {
		if id := q.Get(key); id != "" {
			if a, ok := findByID(accts, id); ok {
				v.Notice = strings.Replace(tmpl, "%s", a.Address, 1)
				if key == "connected" || key == "reconnected" {
					v.Notice += " " + sendingSentence(a)
				}
				if key == "granted" && q.Get("partial") == "1" {
					v.Notice = "Only part of the calendar access was granted for " + a.Address + ". Use Grant missing calendar access to finish."
				}
			}
		}
	}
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

// css is the shared webui modules plus the account row: swatch, status chip,
// the action bar and the typed disconnect confirmation.
var css = webui.Tokens + webui.Base + `
.top{display:flex;flex-wrap:wrap;gap:1rem;align-items:flex-end;justify-content:space-between}
.top h1{margin:0}
.top p{margin:.25rem 0 0}
form{margin:0}
ul.accts{list-style:none;margin:0;padding:0;display:grid;gap:1rem}
ul.accts .card{margin:0}
.swatch{display:inline-grid;place-items:center;flex:none;width:2.5rem;height:2.5rem;border-radius:var(--radius);font-weight:700;border:1px solid var(--line)}
.pat-stripes{background-image:repeating-linear-gradient(45deg,rgba(0,0,0,.28) 0 4px,transparent 4px 9px)}
.pat-dots{background-image:radial-gradient(rgba(0,0,0,.35) 2px,transparent 2px);background-size:8px 8px}
.pat-checks{background-image:conic-gradient(rgba(0,0,0,.3) 25%,transparent 0 50%,rgba(0,0,0,.3) 0 75%,transparent 0);background-size:10px 10px}
.chip.ok{color:var(--ok)}.chip.needs_reauth,.chip.error{color:var(--bad)}.chip.disconnected,.chip.provider_disabled{color:var(--muted)}
.badge{display:inline-block;padding:0 .5rem;border:1px solid var(--field);border-radius:var(--radius);font-size:.833rem;font-weight:600}
.notice{border-color:var(--ok);color:var(--ok)}
.err{color:var(--bad)}
.lead{font-weight:600}
details.help{margin:1rem 0}
details.help>summary{display:inline-flex;align-items:center;min-height:var(--target);cursor:pointer;color:var(--accent)}
details.help p{margin:0;color:var(--muted)}
.head{display:flex;gap:1rem;align-items:flex-start}
.ident{display:grid;gap:.25rem;min-width:0;flex:1}
.ident .mono{font-weight:600}
.meta{color:var(--muted);font-size:.833rem}
.bar{display:flex;flex-wrap:wrap;gap:.5rem;justify-content:space-between;margin-top:1rem;padding-top:1rem;border-top:1px solid var(--line)}
.group{display:flex;flex-wrap:wrap;gap:.5rem}
details.danger-zone>summary{list-style:none;display:inline-flex;align-items:center;min-height:var(--target);padding:.5rem 1rem;border:1px solid var(--bad);border-radius:var(--radius);color:var(--bad);font-weight:600;cursor:pointer}
details.danger-zone>summary::-webkit-details-marker{display:none}
details.danger-zone[open]{flex-basis:100%}
details.danger-zone[open]>summary{color:var(--fg);border-color:var(--field)}
details.danger-zone .opened,details.danger-zone[open] .closed{display:none}
details.danger-zone[open] .opened{display:inline}
.confirm{margin-top:.5rem;border-color:var(--bad)}
.confirm p{color:var(--bad)}
.confirm form{display:flex;flex-wrap:wrap;gap:.5rem;align-items:center}
.confirm label{flex-basis:100%}
.confirm input{flex:1 1 12rem;min-width:0;min-height:var(--target);padding:0 .5rem;font:inherit;border:1px solid var(--field);border-radius:var(--radius);background:var(--card);color:var(--fg)}
button.quiet{background:none;border:none;color:var(--accent);text-decoration:underline;padding:0;min-height:var(--target)}
.confirm button.danger{background:var(--bad);color:var(--card)}
`

var pageTmpl = template.Must(template.New("page").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>moose accounts</title><style>` + css + `</style></head>
<body><main>
<header class="top">
 <div><h1>Connected accounts</h1>
 <p class="note">The mail accounts Claude can reach through this moose connection.</p></div>
 <div class="group">{{range .Providers}}<form method="post" action="/connect/{{.Name}}/start"><input type="hidden" name="csrf" value="{{$.CSRF}}"><button class="primary" type="submit">Connect {{.Label}} account</button></form>{{end}}</div>
</header>
<details class="help"><summary>What happens when I connect?</summary>
 {{range .Providers}}<p><b>{{.Label}}.</b> {{.Help}}</p>{{end}}
</details>
{{if .Notice}}<p class="card notice" role="status">{{.Notice}}</p>{{end}}
{{if .SendNote}}<p class="note">{{.SendNote}}</p>{{end}}
{{if .Rows}}<ul class="accts">
{{range .Rows}}<li class="card"><section aria-labelledby="n-{{.ID}}">
 <div class="head">
  <span class="swatch pat-{{.Pattern}}" style="background-color:{{.Hex}};color:{{.Ink}}" role="img" aria-label="Colour {{.ColorName}}" title="{{.ColorName}}">{{.Initial}}</span>
  <div class="ident">
   <div class="mono" id="n-{{.ID}}">{{.Address}} <span class="badge">{{.ProviderLabel}}</span></div>
   <div class="lead"><span class="chip {{.Status}}">{{.AccessLine}}</span></div>
   <div class="lead">{{.SendLine}}</div>
   <div class="meta">{{.LastSync}}</div>
   <div class="meta">{{if .IsDefault}}Default · {{end}}{{.ColorName}}</div>
   {{if .ReadOnlyNote}}<div class="meta">{{.ReadOnlyNote}}</div>{{end}}
   {{if .SendScopeNote}}<div class="meta">{{.SendScopeNote}}</div>{{end}}
   {{if .CalendarLine}}<div class="meta">{{.CalendarLine}}</div>{{end}}
   {{if .DisplayName}}<div class="meta">{{.DisplayName}}{{if .Groups}} · {{.Groups}}{{end}}</div>{{end}}
   {{if .Problem}}<div class="err">{{.Problem}}</div><div class="meta">Details: {{.LastError}}</div>{{end}}
  </div>
 </div>
 <div class="bar">
  <div class="group">
   {{if .CanReconnect}}<form method="post" action="/connect/{{.Provider}}/start"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="account_id" value="{{.ID}}"><button class="primary" type="submit">Reconnect</button></form>{{end}}
   {{if .SendEnabled}}<form method="post" action="/connect/accounts/{{.ID}}/disable-send"><input type="hidden" name="csrf" value="{{$.CSRF}}"><button type="submit">Turn off sending</button></form>{{end}}
   {{if .CanEnableSend}}<form method="post" action="/connect/accounts/{{.ID}}/enable-send"><input type="hidden" name="csrf" value="{{$.CSRF}}"><button type="submit">Enable sending...</button></form>{{end}}
   {{if .CanGrantCalendar}}<form method="post" action="/connect/accounts/{{.ID}}/grant-calendar"><input type="hidden" name="csrf" value="{{$.CSRF}}"><button type="submit">{{.GrantLabel}}</button></form>{{end}}
  </div>
  {{if .CanRefreshConsent}}<form method="post" action="/connect/{{.Provider}}/start"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="account_id" value="{{.ID}}"><button class="quiet" type="submit">Reconnect with {{.ProviderLabel}}</button></form>{{end}}
  {{if not .Disconnected}}<details class="danger-zone"><summary><span class="closed">Disconnect...</span><span class="opened">Cancel</span></summary>
   <div class="card confirm">
   <p>This deletes the stored {{.ProviderLabel}} tokens for <b>{{.Address}}</b>. Claude loses access until you connect it again.</p>
   <form method="post" action="/connect/accounts/{{.ID}}/disconnect"><input type="hidden" name="csrf" value="{{$.CSRF}}">
    <label for="c-{{.ID}}">Type <b>{{.Address}}</b> to confirm</label>
    <input type="text" id="c-{{.ID}}" name="confirm" autocomplete="off" spellcheck="false" autocapitalize="off" required>
    <button class="danger" type="submit">Disconnect account</button></form>
   </div>
  </details>{{end}}
 </div>
</section></li>{{end}}
</ul>{{else}}<p class="card note">No accounts connected yet. Use a Connect button above to add your first one.</p>{{end}}
</main></body></html>`))

var errTmpl = template.Must(template.New("err").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>{{.Title}}</title><style>` + css + `</style></head>
<body><main><h1>{{.Title}}</h1><p role="alert">{{.Message}}</p><p><a class="btn primary" href="{{.Href}}">{{.Label}}</a></p></main></body></html>`))
