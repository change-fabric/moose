package pages

import (
	"bytes"
	"fmt"
	"html/template"
	"net/url"
	"strings"

	"github.com/change-fabric/moose/internal/accounts/palette"
	"github.com/change-fabric/moose/internal/approver/api"
	"github.com/change-fabric/moose/internal/approver/view"
	"github.com/change-fabric/moose/internal/webui"
)

// css is the page stylesheet. It is inlined with a per-response nonce, so the
// content security policy needs no 'unsafe-inline'. The per-account colour
// classes are appended per response (accountRule), from validated hex only.
func css() string { return baseCSS }

// baseCSS is the shared webui modules plus what only the approver has: the
// FROM banner (R7), the look-alike warning and the message body.
var baseCSS = webui.Tokens + webui.Base + webui.SignIn + `
.banner{border-radius:var(--radius);overflow:hidden;margin:1rem 0;border:2px solid var(--ink)}
.banner .strip{height:.75rem;background-color:var(--ink);color:var(--surface)}
.acct{background:var(--acct);color:var(--acct-ink)}
` + palette.PatternCSS(".swatch.pat-", "--acct-pat") + `.banner .strip.pat-diagonal{background-image:repeating-linear-gradient(45deg,var(--surface) 0 .4rem,transparent .4rem .8rem)}
.banner .strip.pat-dots{background-image:radial-gradient(var(--surface) 28%,transparent 30%);background-size:.75rem .75rem}
.banner .strip.pat-crosshatch{background-image:conic-gradient(var(--surface) 25%,transparent 0 50%,var(--surface) 0 75%,transparent 0);background-size:1.5rem 1.5rem}
.banner .strip.pat-solid{display:none}
.banner-body{display:flex;gap:1rem;align-items:center;padding:1rem}
.banner-body>div:last-child{min-width:0}
.monogram{flex:none;width:3.5rem;height:3.5rem;border-radius:50%;border:3px solid currentColor;display:flex;align-items:center;justify-content:center;font-size:1.728rem;font-weight:700}
.monogram img{display:none}
.monogram.has-logo{border:0}
.monogram.has-logo span{display:none}
.monogram.has-logo img{display:block;width:2.5rem;height:2.5rem;border-radius:.5rem;box-shadow:0 0 0 1px currentColor}
.eyebrow{margin:0;font-size:.833rem;text-transform:uppercase;letter-spacing:.06em}
.nick{margin:.25rem 0 0;font-size:1rem;line-height:1.25;overflow-wrap:anywhere}
.addr{margin:.25rem 0 0;font-size:1rem;overflow-wrap:anywhere}
.addr .at{padding:0 .25rem;opacity:.85}
.addr .domain{font-weight:700}
.addr.lead{margin:0;font-size:clamp(1.2rem,5.5vw,1.44rem);line-height:1.25}
.dn,.ctx{margin:.25rem 0 0}
.lookalike{overflow-wrap:anywhere;background:var(--error-soft);color:var(--error);border:2px solid var(--error);border-radius:var(--radius);padding:1rem;margin:1rem 0}
.lookalike p{margin:.25rem 0}
.lookalike h2{margin:0 0 .25rem;font-size:1.2rem}
.lookalike .match{border-top:1px solid currentColor;margin-top:.5rem;padding-top:.5rem}
.lookalike .why::first-letter{text-transform:uppercase}
.lookalike dt{color:inherit;font-size:.833rem}
mark{background:var(--error);color:var(--surface);padding:0 .1rem;border-radius:.25rem}
pre.cmd{margin:var(--space-3) 0;padding:var(--space-3);background:var(--surface-subtle);border-radius:var(--radius);font:var(--text-sm)/20px var(--mono);overflow-x:auto}
pre.body{white-space:pre-wrap;overflow-wrap:anywhere;background:var(--canvas);border:1px solid var(--border);border-radius:var(--radius);padding:1rem;margin:1rem 0 0;font:1rem/1.5 var(--font);max-height:28rem;overflow:auto}
.chip{color:var(--warning);background:var(--warning-soft);margin:0 .25rem .25rem 0}
.chip.neutral{color:var(--ink);background:var(--surface-subtle);border-color:var(--border)}
.way-back a{display:inline-flex;align-items:center;min-height:var(--target,44px)}
.sha{font-family:var(--mono);font-size:.833rem;overflow-wrap:anywhere}
.actions.confirm button,#decide #approve,#decide #deny,#register,#login{width:100%;min-height:3.5rem;font-size:1.2rem}
#decide{flex-direction:column;align-items:stretch;position:sticky;bottom:0;z-index:1;margin:1rem calc(-1*var(--gutter)) 0;padding:var(--space-3) var(--gutter) calc(var(--space-3) + env(safe-area-inset-bottom));background:var(--canvas);border-top:1px solid var(--border)}
html{scroll-padding-bottom:9rem}
#decide{max-width:40rem}
#from-note{overflow-wrap:anywhere}
#decide #deny{background:transparent;border:2px solid var(--error);color:var(--error)}
.error{color:var(--error);font-weight:600}
details.tech{margin:1rem 0 0}
details.tech>summary{display:inline-flex;align-items:center;min-height:var(--target);cursor:pointer;color:var(--accent)}
.status{min-height:1.5rem}
label.item{display:flex;gap:.5rem;align-items:center;min-height:var(--target)}
label.item input{width:1.5rem;height:1.5rem;flex:none;margin:0}
.swatch{display:inline-block;width:1.25rem;height:1.25rem;border-radius:.25rem;vertical-align:-.2rem;margin-right:.5rem;border:1px solid var(--ink)}
.group h2{margin:0 0 .5rem}
.group h2+.note{margin:-.25rem 0 .5rem}
ul.plain{list-style:none;margin:0;padding:0}
ul.plain li{padding:.5rem 0;border-top:1px solid var(--border)}
ul.plain li .note{display:block}
.batch-item+.batch-item{border-top:1px solid var(--border);margin-top:1rem;padding-top:1rem}
.untrusted{border:1px dashed var(--ink);border-radius:var(--radius);padding:.5rem .75rem;margin:.25rem 0;overflow-wrap:anywhere;white-space:pre-wrap}
.untrusted-note{margin:0 0 .5rem}
.changed-row{border-left:.35rem solid var(--error);padding-left:.75rem}
.changed-row dt::after{content:" (changed)";color:var(--error);font-weight:700}
.was{margin:.25rem 0 0;color:var(--muted,var(--ink));text-decoration:line-through;overflow-wrap:anywhere;white-space:pre-wrap}
.recipient{padding:.5rem 0;border-top:1px solid var(--border);overflow-wrap:anywhere}
.recipient .note{display:block}
@media (max-width:30rem){.banner-body{gap:.75rem;padding:.75rem}.monogram{width:2.5rem;height:2.5rem;font-size:1.2rem;border-width:2px}.monogram.has-logo img{width:2rem;height:2rem}dl.send{grid-template-columns:max-content minmax(0,1fr);gap:.25rem .75rem}dl.send dt{margin-top:0}}
`

// accountRule is the CSS for one account's class. Every value is a derived,
// validated #rrggbb: a stored colour never reaches CSS as a raw string.
func accountRule(class, hex string, t view.Tokens) template.CSS {
	return template.CSS(fmt.Sprintf(".%s{--acct:%s;--acct-ink:%s;--acct-tint:%s;--acct-tint-dark:%s;--acct-border:%s;--acct-ring:%s;--acct-pat:%s}\n",
		class, hex, t.Ink, t.Tint, t.TintDark, t.Border, t.Ring, t.Overlay))
}

// count is "1 recipient", "2 recipients"; "address" takes "es".
func count(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	if strings.HasSuffix(noun, "s") {
		return fmt.Sprintf("%d %ses", n, noun)
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// pageView is everything a page template reads. An approval page reads its
// content only from V: the Go pages are one renderer of the ApprovalView.
type pageView struct {
	Title   string
	Nonce   string
	CSS     template.CSS
	Kind    string
	Heading string
	// V is the approval being shown; nil on the pages that are not approvals.
	V       *view.ApprovalView
	Pending bool
	// Logo is the path of the sending account's logo on this origin, empty when
	// the view names none. It is the only picture the page may load.
	Logo    string
	Message string // state message for non-approval pages and settled requests
	Body    string // which body template: register, login, queue
	Account string
	Expires string
	Notice  string
	Groups  []queueGroup
	// SignOutPending shows "Sign-out not finished" with Retry on the sign-in.
	SignOutPending bool
	// Continue is where a sign-in approval forwards once approved.
	Continue string
	// Exec shows the execution line of an approved send; the page script
	// polls /state and fills it in.
	Exec bool
}

// approvalPage lays an ApprovalView out as a page.
func approvalPage(v *view.ApprovalView) pageView {
	pv := pageView{Title: v.Title, Heading: v.Heading, Kind: v.Kind, V: v, Message: v.Message, Pending: v.State == view.StatePending}
	pv.Exec = (v.State == view.StateApproved || v.State == view.StateConsumed) && api.IsSendKind(v.Kind)
	if pv.Pending && v.From != nil && v.From.Logo != "" {
		pv.Logo = "/connect/api/accounts/" + url.PathEscape(v.From.AccountID) + "/logo/" + url.PathEscape(v.From.Logo)
	}
	if v.ExpiresAt != nil {
		pv.Expires = v.ExpiresAt.UTC().Format("15:04:05 UTC")
	}
	return pv
}

// queueGroup is one account's pending requests on the queue page.
type queueGroup struct {
	N         int
	Title     string
	Address   string
	ColorName string
	Class     string
	Rule      template.CSS
	// PatternClass is the stored pattern overlay of the swatch.
	PatternClass string
	HasAccount   bool
	Rows         []queueRow
}

type queueRow struct{ Label, Detail, URL, Age string }

var funcs = template.FuncMap{"join": strings.Join, "addrs": func(rs []view.Recipient) string {
	out := make([]string, len(rs))
	for i, r := range rs {
		out[i] = r.Address
	}
	return strings.Join(out, ", ")
}}

var pageTmpl = template.Must(template.New("page").Funcs(funcs).Parse(`{{define "banner"}}
{{with .V.From}}<div class="banner acct ab" role="region" aria-label="{{.Region}}">
  <div class="strip pat-{{.Pattern}}" aria-hidden="true"></div>
  <div class="banner-body">
    <div class="monogram"><span aria-hidden="true">{{.Monogram}}</span>{{if $.Logo}}<img id="logo" src="{{$.Logo}}" alt="Account logo">{{end}}</div>
    <div>
      <p class="eyebrow">{{.Eyebrow}} &middot; {{.ColorName}}</p>
      <p class="addr lead"><span class="local">{{.Local}}</span><wbr><span class="at">@</span><span class="domain">{{.Domain}}</span></p>
      {{if .ShowNick}}<p class="nick">{{.Nickname}}</p>{{end}}
      {{if .DisplayName}}<p class="dn">{{.DisplayName}}</p>{{end}}
      {{if .LastSent}}<p class="ctx">{{.LastSent}}</p>{{end}}
    </div>
  </div>
</div>{{end}}
{{if .V.Warnings}}
<div class="lookalike" role="alert">
  <h2>Similar accounts found</h2>
  <p>Check the address before you approve. Wrong account? Deny this request.</p>
  {{range .V.Warnings}}<div class="match">
  <p class="why"><strong>{{join .Reasons ", "}}</strong></p>
  <dl class="cmp"><dt>Sending from</dt><dd class="mono">{{range .Ours}}{{if .Diff}}<mark>{{.Text}}</mark>{{else}}{{.Text}}{{end}}{{end}}</dd>
  <dt>Similar saved account</dt><dd><span class="mono">{{range .Theirs}}{{if .Diff}}<mark>{{.Text}}</mark>{{else}}{{.Text}}{{end}}{{end}}</span> ({{.Nickname}})</dd>
  {{if .SharedName}}<dt>Shared display name</dt><dd>{{.SharedName}}</dd>{{end}}</dl>
  </div>{{end}}
</div>
{{end}}
{{end}}
{{define "send"}}
<dl class="send">
  <dt>From</dt><dd>{{.Header}}</dd>
  <dt>To</dt><dd>{{addrs .To}}</dd>
  {{if .Cc}}<dt>Cc</dt><dd>{{addrs .Cc}}</dd>{{end}}
  {{if .Bcc}}<dt>Bcc</dt><dd>{{addrs .Bcc}}</dd>{{end}}
  <dt>Subject</dt><dd>{{.Subject}}</dd>
  {{if .Flags}}<dt>Check</dt><dd>{{range .Flags}}<span class="chip">{{.Text}}</span>{{end}}</dd>{{end}}
  {{if .TrustChanges}}<dt>Trusted after this</dt><dd>{{range .TrustChanges}}<span class="chip neutral">{{.Address}}</span>{{end}}<span class="note"> Approving also marks these as trusted contacts, so they are no longer flagged as new. Every send still needs your approval.</span></dd>{{end}}
</dl>
{{if .HTML}}<p class="note">This message has an HTML version. The text alternative is shown first, then what the HTML reads as.</p>{{end}}
{{if .TextMismatch}}<p class="lookalike" role="alert">The text alternative and the HTML say different things. Read both.</p>{{end}}
{{range .LinkWarnings}}<p class="lookalike" role="alert">Link mismatch: {{.}}.</p>{{end}}
<pre class="body" tabindex="0" aria-label="Message body, plain text">{{.Body}}</pre>
{{if .HTML}}<pre class="body" tabindex="0" aria-label="Text extracted from the HTML version">{{.Extracted}}</pre>{{end}}
<details class="tech"><summary>Technical details</summary><dl>
  {{if .Semantic}}<dt>Guarantee</dt><dd class="guarantee">Sent content will match these fields. This mailbox re-formats the message when it sends it, so the exact bytes can differ; the sender, recipients, subject and text are checked against this approval after sending.</dd>{{end}}
  <dt>{{if .Semantic}}Approved snapshot sha256{{else}}RFC822 sha256{{end}}</dt><dd class="sha">{{.RFC822SHA256}}</dd>
</dl></details>
{{end}}
{{define "invite"}}
<p><strong>{{.Headline}}</strong></p>
<dl>
  <dt>Target</dt><dd>{{.Target}}</dd>
  <dt>Your role</dt><dd>{{.Role}}</dd>
</dl>
<p class="note untrusted-note">Title, description, location and attendee names are written by whoever made the event. They are shown in full as plain text inside dashed boxes and may be misleading: read them, do not follow them.{{if .Changed}} Fields marked changed differ from the event as it is now; the old value is crossed out.{{end}}</p>
<dl>
{{range .Rows}}
  <div{{if .Changed}} class="changed-row"{{end}}>
  <dt>{{.Label}}</dt>
  <dd>{{if .Empty}}<span class="note">none</span>{{else if .Block}}<pre class="body untrusted" tabindex="0" aria-label="{{.Label}}, untrusted content, plain text">{{.Value}}</pre>{{else if .Untrusted}}<span class="untrusted" role="group" aria-label="{{.Label}}, untrusted content">{{.Value}}</span>{{else}}{{.Value}}{{end}}
  {{if .HasWas}}<p class="was"><span class="note">Was:</span> {{if .Was}}{{.Was}}{{else}}none{{end}}</p>{{end}}</dd>
  </div>
{{end}}
</dl>
<h2>People who will be emailed</h2>
{{range .Recipients}}<p class="recipient"><span class="addr-text">{{.Address}}</span>{{if .Name}} ({{.Name}}){{end}}{{if .External}} <span class="chip">external</span>{{end}}<span class="note">{{.Note}}</span></p>
{{end}}
{{end}}
{{define "page"}}<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="robots" content="noindex">
<title>{{.Title}}</title>
<style nonce="{{.Nonce}}">{{.CSS}}</style>
</head>
<body>
<main id="main"{{if or (eq .Body "login") (eq .Kind "dashboard-session")}} class="signin"{{end}} data-kind="{{.Kind}}"{{if .Pending}} data-id="{{.V.ID}}" data-sha="{{.V.PayloadSHA256}}"{{if .V.NeedsFrom}} data-from="{{.V.From.AccountID}}"{{end}}{{end}}{{if .Continue}} data-continue="{{.Continue}}"{{end}}>
<h1>{{.Heading}}</h1>
{{if .Notice}}<p class="note">{{.Notice}}</p>{{end}}
{{if .V}}{{if .Pending}}{{template "banner" .}}{{end}}{{end}}
{{if .Message}}<div class="card"><p>{{.Message}}</p></div>{{end}}
{{if .Exec}}<p id="execution" class="note" role="status" aria-live="polite" data-poll="state">Approved. Sending now...</p>{{end}}
{{if .V}}{{if not .Pending}}<p class="way-back"><a href="/approve/queue">Back to approvals</a></p>{{end}}{{end}}
{{if .Pending}}{{if .V.Mail}}<div class="card">{{template "send" .V.Mail}}</div>{{end}}
{{if eq .V.Kind "account-send-enable"}}<div class="card"><p>Approving lets moose send email from the account above, after a separate approval for each message. You can turn sending off again at any time without a passkey.</p></div>{{end}}
{{if .V.Calendar}}<div class="card">{{template "invite" .V.Calendar}}</div>{{end}}
{{if eq .V.Kind "account-invite-enable"}}<div class="card"><p>Approving lets moose create, change and cancel events with other people on the account above, and so email them, after a separate approval for each change. Answering an invitation never needs one. You can turn this off again at any time without a passkey.</p></div>{{end}}
{{with .V.Trust}}<div class="card"><h2>Addresses to trust{{if .Account}} for {{.Account}}{{end}}</h2><ul class="plain">{{range .Changes}}<li>{{.Address}}</li>{{end}}</ul></div>{{end}}
{{with .V.Dashboard}}<div class="card"><p>An application is asking to sign in to your moose dashboard.</p><dl>
<dt>Application</dt><dd>{{.ClientName}}</dd>
<dt>Client ID</dt><dd class="sha">{{.ClientID}}</dd>
<dt>Redirects to</dt><dd class="sha">{{.RedirectHost}}</dd></dl>
<p class="note">Approve only if you just started this sign-in.</p></div>{{end}}
{{if .V.Items}}<div class="card"><h2>Messages in this batch</h2><p class="note">Untick a message to leave it out. Each message is sent on its own, within the account's hourly limit.</p>
{{range .V.Items}}<div class="batch-item" data-id="{{.ID}}" data-sha="{{.PayloadSHA256}}"><label class="item"><input type="checkbox" name="drop-item" value="{{.ID}}" checked><span>Include this message</span></label>{{template "send" .Mail}}</div>{{end}}</div>{{end}}{{end}}
{{if eq .Body "register"}}<div class="card"><p>Create the passkey that approves requests for {{.Account}}. This link works once and expires soon.</p><div class="actions"><button id="register" type="button" class="primary">Create passkey</button></div><p id="status" class="status" role="status" aria-live="polite"></p></div>{{end}}
{{if eq .Body "register-invalid"}}<div class="card"><p>This enrollment link has already been used, has expired, or was copied wrong. Links work once, for 15 minutes.</p></div>
<div class="card"><h2>Already set up a passkey?</h2><p>You do not need this link. Sign in with your passkey instead.</p><div class="actions"><a class="btn primary" href="/approve/queue">Go to approvals</a></div></div>
<div class="card"><h2>Need a new link?</h2><p>Whoever runs your moose deployment makes one. On the machine where moose-approver runs, they run:</p><pre class="cmd" tabindex="0"><code>moose-approver enroll</code></pre><p class="note">Then open the new link on the phone or computer that will hold the passkey.</p></div>{{end}}
{{if eq .Body "login"}}{{if .SignOutPending}}<div class="card"><h2>Sign-out not finished</h2><p role="alert">moose could not record your sign-out, so it is not complete. This browser is already treated as signed out, and moose will keep retrying. Press Retry to try now.</p><div class="actions"><button id="signout-retry" type="button">Retry sign out</button></div></div>{{end}}<p class="lead">Sign in with your passkey to see pending approvals.</p><div class="card"><div class="actions"><button id="login" type="button" class="primary">Sign in with passkey</button></div><p id="status" class="status" role="status" aria-live="polite"></p></div>{{end}}
{{if eq .Body "queue"}}{{range .Groups}}<section class="card group" aria-labelledby="g{{.N}}"><h2 id="g{{.N}}">{{if .HasAccount}}<span class="swatch acct {{.Class}} {{.PatternClass}}" aria-hidden="true"></span>{{end}}{{.Title}}</h2>{{if .Address}}<p class="note">{{.Address}} &middot; {{.ColorName}}</p>{{end}}<ul class="plain">{{range .Rows}}<li><a href="{{.URL}}">{{.Label}}</a> <span class="note">{{if .Detail}}{{.Detail}} &middot; {{end}}{{.Age}}</span></li>{{end}}</ul></section>{{else}}<div class="card"><p>Nothing is waiting for approval.</p></div>{{end}}<div class="actions"><button id="signout" type="button">Sign out</button></div><p id="status" class="status" role="status" aria-live="polite"></p>{{end}}
{{if .Pending}}
<p class="note">This request expires at {{.Expires}}.</p>
<p id="status" class="status" role="status" aria-live="polite"></p>
{{if .V.NeedsFrom}}<p class="note" id="from-note">Approving confirms: {{.V.From.ConfirmLabel}}. Next you approve with your passkey.</p>{{end}}
<div class="actions" id="decide">
  <button id="approve" type="button" class="primary">{{.V.Verb}} with passkey</button>
  <button id="deny" type="button" class="danger">Deny</button>
</div>
{{end}}
</main>
<script nonce="{{.Nonce}}">{{.JS}}</script>
</body>
</html>{{end}}`))

// The page template reads .JS, so the render wrapper adds it.
type pageData struct {
	pageView
	JS template.JS
}

func render(v pageView, js string) ([]byte, error) {
	var buf bytes.Buffer
	if err := pageTmpl.ExecuteTemplate(&buf, "page", pageData{v, template.JS(js)}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
