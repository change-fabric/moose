package oauthas

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/approver/api"
	"github.com/change-fabric/moose/internal/approver/receipt"
	"github.com/change-fabric/moose/internal/webui"
)

var challengeRE = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

const maxState = 512

// authorize starts a browser transaction. It validates the request, asks the
// approver for a dashboard-session approval bound to a fresh secret polling
// handle, hands the handle to the browser as a cookie, and renders the
// interstitial page that waits for the owner's passkey approval on a phone.
//
// Until the client and redirect URI are known good, errors are shown on this
// page and never redirected, so an unregistered redirect URI is never used.
func (s *Server) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	for _, k := range []string{"client_id", "redirect_uri", "response_type", "code_challenge", "code_challenge_method", "state", "scope"} {
		if len(q[k]) > 1 {
			s.errorPage(w, http.StatusBadRequest, "Invalid request", "The parameter "+k+" appears more than once.")
			return
		}
	}
	client, err := s.d.Store.GetOAuthClient(r.Context(), q.Get("client_id"))
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.errorPage(w, http.StatusBadRequest, "Unknown application", "The application is not registered here.")
		return
	case err != nil:
		s.d.Log.Error("oauthas: load client", "err", err)
		s.errorPage(w, http.StatusInternalServerError, "Something went wrong", "Try again in a moment.")
		return
	}
	redirect := q.Get("redirect_uri")
	if !MatchRedirect(client.RedirectURIs, redirect) {
		s.errorPage(w, http.StatusBadRequest, "Redirect not allowed", "That redirect address is not registered for this application.")
		return
	}
	state := q.Get("state")
	fail := func(code, desc string) { s.redirectError(w, r, redirect, state, code, desc) }

	switch {
	case len(state) > maxState:
		fail("invalid_request", "state is too long")
		return
	case q.Get("response_type") != "code":
		fail("unsupported_response_type", "only response_type=code is supported")
		return
	case q.Get("code_challenge_method") != "S256":
		fail("invalid_request", "code_challenge_method must be S256")
		return
	case !challengeRE.MatchString(q.Get("code_challenge")):
		fail("invalid_request", "code_challenge must be a 43 character base64url S256 challenge")
		return
	}
	resource, err := s.resourceFrom(q["resource"])
	if err != nil {
		fail("invalid_target", err.Error())
		return
	}
	scope, err := parseScope(q.Get("scope"))
	if err != nil {
		fail("invalid_scope", err.Error())
		return
	}

	ru, _ := url.Parse(redirect) // MatchRedirect parsed it
	handle, reused := s.reusableHandle(r, txnCookie, func(t store.AuthTxn) bool {
		return t.ClientID == client.ID && t.RedirectURI == redirect && t.Resource == resource
	})
	if !reused {
		if !s.signIns.allow(clientIP(r), s.d.Now()) {
			w.Header().Set("Retry-After", "600")
			s.errorPage(w, http.StatusTooManyRequests, "Too many sign-ins", tooManyDetail)
			return
		}
		handle = randomToken(32)
	}
	hash := store.HashSecret(handle)
	payload, err := api.Canonical(mustJSON(api.DashboardSessionPayload{
		Owner: s.d.Owner, ClientID: client.ID, ClientName: client.Name, RedirectURIHost: ru.Host, TxnHash: hash,
	}))
	if err != nil {
		s.d.Log.Error("oauthas: canonical payload", "err", err)
		s.errorPage(w, http.StatusInternalServerError, "Something went wrong", "Try again in a moment.")
		return
	}
	wantSHA := api.SHA256(payload)
	resp, _, err := s.d.Approver.Create(r.Context(), api.CreateBody{
		IdempotencyKey: "oauth-txn-" + hash, Kind: api.KindDashboardSession, Payload: payload,
	})
	if tooManySignIns(err) {
		w.Header().Set("Retry-After", "600")
		s.errorPage(w, http.StatusTooManyRequests, "Too many sign-ins", tooManyDetail)
		return
	}
	if err != nil || resp.PayloadSHA256 != wantSHA || resp.RequestID == "" || resp.ApprovalURL == "" {
		s.d.Log.Error("oauthas: create approval", "err", err, "hash_matches", resp.PayloadSHA256 == wantSHA)
		s.errorPage(w, http.StatusBadGateway, "Approval is unavailable", "The approval service did not answer. Try again in a moment.")
		return
	}
	now := s.d.Now()
	if reused {
		// The same approval now completes this attempt: its PKCE challenge,
		// state and scope replace the earlier one's.
		_, _ = s.d.Store.TakeAuthTxn(r.Context(), hash, now)
	}
	if err := s.d.Store.PutAuthTxn(r.Context(), store.AuthTxn{
		Hash: hash, Owner: s.d.Owner, ClientID: client.ID, RedirectURI: redirect, CodeChallenge: q.Get("code_challenge"),
		Resource: resource, Scope: scope, State: state, RequestID: resp.RequestID, PayloadSHA256: wantSHA,
		Expires: now.Add(TxnTTL),
	}); err != nil {
		s.d.Log.Error("oauthas: store txn", "err", err)
		s.errorPage(w, http.StatusInternalServerError, "Something went wrong", "Try again in a moment.")
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: txnCookie, Value: handle, Path: AuthorizePath, MaxAge: int(TxnTTL / time.Second),
		HttpOnly: true, Secure: !s.d.InsecureCookies, SameSite: http.SameSiteLaxMode,
	})
	s.waitPage(w, client.Name, ru.Host, resp.ApprovalURL, resp.RequestID, wantSHA, "An application is asking to connect to your "+s.resourceName(resource)+".", PollPath, ContinuePath)
}

// resourceFrom checks the RFC 8707 resource indicators. Absent means the
// default (first) resource; a given one must equal a configured resource
// exactly, and two different ones are refused: a grant is for one resource.
func (s *Server) resourceFrom(vals []string) (string, error) {
	chosen := ""
	for _, v := range vals {
		if _, ok := s.resourceByAudience(v); !ok {
			return "", fmt.Errorf("resource must be one of %s", s.resourceList())
		}
		if chosen != "" && chosen != v {
			return "", errors.New("a grant is for one resource; request each resource with its own login")
		}
		chosen = v
	}
	if chosen == "" {
		chosen = s.resources[0].Audience
	}
	return chosen, nil
}

func (s *Server) resourceList() string {
	names := make([]string, len(s.resources))
	for i, r := range s.resources {
		names[i] = r.Audience
	}
	return strings.Join(names, ", ")
}

func parseScope(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return ScopeMCP, nil
	}
	for _, sc := range strings.Fields(raw) {
		if sc != ScopeMCP {
			return "", fmt.Errorf("unsupported scope %q", sc)
		}
	}
	return ScopeMCP, nil
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// redirectError sends the user agent back to the client with an OAuth error.
func (s *Server) redirectError(w http.ResponseWriter, r *http.Request, redirect, state, code, desc string) {
	u, err := url.Parse(redirect)
	if err != nil {
		s.errorPage(w, http.StatusBadRequest, "Invalid request", desc)
		return
	}
	q := u.Query()
	q.Set("error", code)
	q.Set("error_description", desc)
	if state != "" {
		q.Set("state", state)
	}
	q.Set("iss", s.issuer)
	u.RawQuery = q.Encode()
	http.Redirect(w, r, u.String(), http.StatusSeeOther)
}

// ---- poll ----

type pollResponse struct {
	Status   string `json:"status"`
	Redirect string `json:"redirect,omitempty"`
	Note     string `json:"note,omitempty"`
}

// poll reports where the dashboard approval stands. It only answers a browser
// holding the transaction's secret handle. Once the approver says approved, it
// verifies the signed receipt against the stored request, takes the
// transaction (only one poll can), consumes the approval, and answers with the
// redirect carrying a fresh single-use authorization code.
func (s *Server) poll(w http.ResponseWriter, r *http.Request) {
	txn, ok := s.completeTxn(w, r, txnCookie, AuthorizePath, false)
	if !ok {
		return
	}
	ctx, now := r.Context(), s.d.Now()
	code := "mac_" + randomToken(32)
	if err := s.d.Store.CreateAuthCode(ctx, store.AuthCode{
		Hash: store.HashSecret(code), Owner: txn.Owner, ClientID: txn.ClientID, RedirectURI: txn.RedirectURI,
		CodeChallenge: txn.CodeChallenge, Resource: txn.Resource, FamilyID: "fam_" + randomToken(16),
		Created: now.UTC(), Expires: now.Add(CodeTTL).UTC(),
	}); err != nil {
		s.d.Log.Error("oauthas: store code", "err", err)
		writeJSON(w, http.StatusInternalServerError, pollResponse{Status: "error"})
		return
	}
	u, err := url.Parse(txn.RedirectURI)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, pollResponse{Status: "error"})
		return
	}
	q := u.Query()
	q.Set("code", code)
	if txn.State != "" {
		q.Set("state", txn.State)
	}
	q.Set("iss", s.issuer)
	u.RawQuery = q.Encode()
	s.clearCookie(w, txnCookie, AuthorizePath)
	writeJSON(w, http.StatusOK, pollResponse{Status: "approved", Redirect: u.String()})
}

// completeTxn is the part of a poll the OAuth login and the dashboard login
// share. It writes the response itself and returns false unless the approver
// has approved the transaction named by the browser's cookie, the receipt
// verifies, this poll took the transaction and the approval was consumed.
// dashboard says which kind of transaction the endpoint serves, so a handle
// from one flow never completes the other.
func (s *Server) completeTxn(w http.ResponseWriter, r *http.Request, cookie, cookiePath string, dashboard bool) (store.AuthTxn, bool) {
	c, err := r.Cookie(cookie)
	if err != nil || c.Value == "" {
		writeJSON(w, http.StatusNotFound, pollResponse{Status: "unknown"})
		return store.AuthTxn{}, false
	}
	ctx := r.Context()
	now := s.d.Now()
	hash := store.HashSecret(c.Value)
	txn, err := s.d.Store.GetAuthTxn(ctx, hash, now)
	if errors.Is(err, store.ErrNotFound) || (err == nil && (txn.ClientID == DashboardClientID) != dashboard) {
		writeJSON(w, http.StatusNotFound, pollResponse{Status: "unknown"})
		return store.AuthTxn{}, false
	}
	if err != nil {
		s.d.Log.Error("oauthas: poll load txn", "err", err)
		writeJSON(w, http.StatusInternalServerError, pollResponse{Status: "error"})
		return store.AuthTxn{}, false
	}
	st, err := s.d.Approver.Status(ctx, txn.RequestID)
	if err != nil {
		s.d.Log.Warn("oauthas: poll approver status", "err", err)
		writeJSON(w, http.StatusOK, pollResponse{Status: "pending", Note: "approval service unreachable"})
		return store.AuthTxn{}, false
	}
	switch st.Status {
	case "pending":
		writeJSON(w, http.StatusOK, pollResponse{Status: "pending"})
		return store.AuthTxn{}, false
	case "denied", "expired":
		_, _ = s.d.Store.TakeAuthTxn(ctx, hash, now)
		s.clearCookie(w, cookie, cookiePath)
		writeJSON(w, http.StatusOK, pollResponse{Status: st.Status})
		return store.AuthTxn{}, false
	case "approved":
	default: // consumed, or anything unknown: this transaction cannot complete
		writeJSON(w, http.StatusConflict, pollResponse{Status: "rejected"})
		return store.AuthTxn{}, false
	}
	if st.RequestID != txn.RequestID || st.Receipt == nil {
		writeJSON(w, http.StatusForbidden, pollResponse{Status: "rejected"})
		return store.AuthTxn{}, false
	}
	if err := receipt.Verify(s.d.ReceiptKey, *st.Receipt, receipt.Want{
		RequestID: txn.RequestID, Kind: api.KindDashboardSession, PayloadSHA256: txn.PayloadSHA256,
		RPID: s.d.RPID, Now: now,
	}); err != nil {
		s.d.Log.Warn("oauthas: poll receipt rejected", "err", err)
		writeJSON(w, http.StatusForbidden, pollResponse{Status: "rejected"})
		return store.AuthTxn{}, false
	}
	taken, err := s.d.Store.TakeAuthTxn(ctx, hash, now)
	if err != nil {
		// Another poll took it, or it expired.
		writeJSON(w, http.StatusNotFound, pollResponse{Status: "unknown"})
		return store.AuthTxn{}, false
	}
	// A repeat /authorize may have replaced the transaction since it was
	// loaded above. Complete the one actually claimed, whose PKCE challenge
	// and state are current, as long as it is still bound to this approval.
	if taken.RequestID != txn.RequestID || taken.PayloadSHA256 != txn.PayloadSHA256 || taken.ClientID != txn.ClientID {
		writeJSON(w, http.StatusForbidden, pollResponse{Status: "rejected"})
		return store.AuthTxn{}, false
	}
	txn = taken
	if _, err := s.d.Approver.Consume(ctx, txn.RequestID, "oauth:"+hash); err != nil {
		s.d.Log.Warn("oauthas: consume approval", "err", err)
		s.clearCookie(w, cookie, cookiePath)
		writeJSON(w, http.StatusBadGateway, pollResponse{Status: "error", Note: "approval could not be completed; start again"})
		return store.AuthTxn{}, false
	}
	return txn, true
}

func (s *Server) clearCookie(w http.ResponseWriter, name, path string) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: "", Path: path, MaxAge: -1,
		HttpOnly: true, Secure: !s.d.InsecureCookies, SameSite: http.SameSiteLaxMode})
}

// ---- pages ----

// pageTmpl is the one sign-in page. The passkey button is always the primary
// action: when the approval page shares this origin it runs the passkey
// ceremony in place (a synced passkey works on a laptop as well as a phone),
// and otherwise it opens the approval page. The QR code is a secondary path
// for a computer without the passkey; it shows only where a fine pointer and
// a wide viewport say this is a computer, never on a phone.
var pageTmpl = template.Must(template.New("wait").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Sign in to moose</title>
<style>
` + webui.Tokens + webui.Base + `
main{max-width:32rem}
.lead{color:var(--muted);margin:0 0 1rem}
.sign{padding:1.5rem}
.sign dl{margin-bottom:1.5rem}
.sign .actions{margin:0}
.sign .actions .primary{width:100%;min-height:3.5rem;font-size:1.2rem}
#status{margin:1rem 0 0;font-weight:600;min-height:1.5rem}
#status.bad{color:var(--error)}
.alt{display:none;gap:1.5rem;align-items:center}
.alt h2{margin:0 0 .5rem;font-size:1rem}
.alt p{margin:0;color:var(--muted)}
.qr{flex:none;background:#fff;padding:.5rem;border-radius:var(--radius);border:1px solid var(--border)}.qr svg{display:block;width:8.5rem;height:8.5rem}
@media (hover:hover) and (pointer:fine) and (min-width:40rem){.alt{display:flex}}
.sr{position:absolute;width:1px;height:1px;overflow:hidden;clip:rect(0 0 0 0)}
#paste textarea{display:block;width:100%;min-height:6rem;margin:1rem 0 0;font:.833rem/1.5 var(--mono);padding:.5rem;border:1px solid var(--control-edge);border-radius:var(--radius);background:var(--canvas);color:var(--ink);resize:vertical}
</style></head><body><main>
<h1>Sign in to moose</h1>
<p class="lead">{{.Lead}}{{if not .Resume}} Check the details, then approve with your passkey.{{end}}</p>
{{if .Resume}}<p id="status" role="status" aria-live="polite">Finishing your sign-in</p>{{else}}<section class="card sign" id="sign" aria-label="Approve this sign-in">
<dl><dt>Application</dt><dd>{{.Client}}</dd><dt>Signs in at</dt><dd>{{.Host}}</dd></dl>
<div class="actions">{{if .Start}}<a id="passkey" class="btn primary" href="#" data-id="" data-sha="" data-start="{{.Start}}" data-csrf="{{.CSRF}}">Sign in with passkey</a>{{else}}<a id="passkey" class="btn primary" href="{{.Href}}" data-id="{{.ID}}" data-sha="{{.SHA}}" data-begin="{{.URL}}/begin" data-finish="{{.URL}}/finish"{{if .NewTab}} target="_blank" rel="noopener"{{end}}>Approve with passkey</a>{{end}}</div>
<p id="status" role="status" aria-live="polite">{{if .Start}}Ready to sign in.{{else}}Ready to approve. This page continues by itself once you do.{{end}}</p>
</section>
<section class="card alt" id="alt"><div class="qr" id="qr"{{if .Start}} hidden{{end}}>{{.QR}}</div><div><h2>Passkey on your phone instead?</h2><p>Scan {{if .Start}}the{{else}}this{{end}} code with your phone camera to approve there. This page continues by itself once you approve.</p>{{if .Start}}<div class="actions"><button type="button" id="phone">Show the code</button></div>{{end}}</div></section>{{end}}
<section id="paste" class="card" hidden><h2>Paste this into Claude Code</h2><p>Copy the sign-in code below and paste it at the <code>URL &gt;</code> prompt. It works once and expires in a few minutes.</p><label for="code" class="sr">Sign-in code</label><textarea id="code" readonly></textarea><div class="actions"><button type="button" id="copy" class="primary">Copy sign-in code</button><a id="here" class="btn" href="#">Claude Code is on this computer</a></div></section>
{{if .Restart}}<p id="restart" hidden><a class="btn" href="{{.Restart}}">Start again</a></p>{{end}}
<noscript><p>This page needs JavaScript to notice the approval. Enable it, then reload.</p></noscript>
<script nonce="{{.Nonce}}">
(function(){
  var el=document.getElementById('status'),pk=document.getElementById('passkey'),alt=document.getElementById('alt'),done=false;
  function stop(t,bad){el.textContent=t;el.className=bad?'bad':'';}
  function finish(t,bad){done=true;stop(t,bad);if(pk)pk.hidden=true;if(alt)alt.hidden=true;var rs=document.getElementById('restart');if(bad&&rs)rs.hidden=false;}
  function b2u(buf){var s='',b=new Uint8Array(buf);for(var i=0;i<b.length;i++)s+=String.fromCharCode(b[i]);return btoa(s).replace(/\+/g,'-').replace(/\//g,'_').replace(/=+$/,'');}
  function u2b(s){s=s.replace(/-/g,'+').replace(/_/g,'/');while(s.length%4)s+='=';var r=atob(s),a=new Uint8Array(r.length);for(var i=0;i<r.length;i++)a[i]=r.charCodeAt(i);return a.buffer;}
  function post(u,body){return fetch(u,{method:'POST',credentials:'same-origin',headers:{'Content-Type':'application/json'},body:JSON.stringify(body)}).then(function(r){return r.json().catch(function(){return {};}).then(function(j){if(!r.ok)throw new Error(j.message||j.error||('HTTP '+r.status));return j;});});}
  function isInline(){try{return !!pk.dataset.begin&&new URL(pk.dataset.begin,location.href).origin===location.origin&&!!(window.PublicKeyCredential&&navigator.credentials);}catch(e){return false;}}
  var starting=null;
  // start creates the sign-in approval on an explicit action; a page load creates nothing.
  function start(){
    if(!pk||!pk.dataset.start||pk.dataset.id)return Promise.resolve();
    if(starting)return starting;
    starting=fetch(pk.dataset.start,{method:'POST',credentials:'same-origin',headers:{'X-Moose-CSRF':pk.dataset.csrf}}).then(function(r){return r.json().catch(function(){return {};}).then(function(j){
      if(!r.ok)throw new Error(j.message||('HTTP '+r.status));
      pk.dataset.id=j.request_id;pk.dataset.sha=j.payload_sha256;pk.dataset.begin=j.approval_url+'/begin';pk.dataset.finish=j.approval_url+'/finish';pk.href=j.href;
      if(j.new_tab){pk.target='_blank';pk.rel='noopener';}
      var q=document.getElementById('qr');if(q&&j.qr){q.innerHTML=j.qr;}
      later(1500);
    });}).catch(function(e){starting=null;throw e;});
    return starting;
  }
  var ph=document.getElementById('phone');
  if(ph)ph.addEventListener('click',function(){ph.disabled=true;start().then(function(){var q=document.getElementById('qr');if(q)q.hidden=false;ph.hidden=true;}).catch(function(e){ph.disabled=false;stop((e&&e.message)||'That did not work.',true);});});
  if(pk)pk.addEventListener('click',function(ev){
    var needStart=!!pk.dataset.start&&!pk.dataset.id;
    if(!needStart&&!isInline())return;
    ev.preventDefault();
    if(pk.getAttribute('aria-disabled')==='true')return;
    pk.setAttribute('aria-disabled','true');
    stop(needStart?'Starting your sign-in':'Complete the passkey prompt');
    start().then(function(){
      if(!isInline()){pk.removeAttribute('aria-disabled');pk.textContent='Open the approval page';stop('Open the approval page to approve. This page continues by itself once you do.');return null;}
      stop('Complete the passkey prompt');
      return ceremony();
    }).catch(fail);
  });
  function ceremony(){
    return post(pk.dataset.begin,{action:'approve',drop:[],items:[{id:pk.dataset.id,payload_sha256:pk.dataset.sha}]}).then(function(j){
      var o=j.publicKey;o.challenge=u2b(o.challenge);
      if(o.allowCredentials)o.allowCredentials.forEach(function(c){c.id=u2b(c.id);});
      return navigator.credentials.get({publicKey:o});
    }).then(function(c){
      var r=c.response;
      return post(pk.dataset.finish,{id:c.id,rawId:b2u(c.rawId),type:c.type,response:{clientDataJSON:b2u(r.clientDataJSON),authenticatorData:b2u(r.authenticatorData),signature:b2u(r.signature),userHandle:r.userHandle?b2u(r.userHandle):undefined},authenticatorAttachment:c.authenticatorAttachment||undefined,clientExtensionResults:c.getClientExtensionResults()});
    }).then(function(){stop('Approved. Signing you in');tick();});
  }
  function fail(e){
    pk.removeAttribute('aria-disabled');
    stop((e&&e.name==='NotAllowedError'?'The passkey prompt was closed.':(e&&e.message)||'That did not work.')+' Try again, or scan the code with your phone.',true);
  }
  function showPaste(u){
    finish('Approved. One step left.');
    var box=document.getElementById('paste'),ta=document.getElementById('code'),b=document.getElementById('copy');
    ta.value=u;document.getElementById('here').href=u;box.hidden=false;
    b.addEventListener('click',function(){
      function manual(){ta.select();b.textContent='Selected. Copy with Cmd+C or Ctrl+C';}
      if(navigator.clipboard){navigator.clipboard.writeText(u).then(function(){b.textContent='Copied';},manual);}else{manual();}
    });
    ta.addEventListener('focus',function(){ta.select();});b.focus();
  }
  var restart={{if .Restart}}'Use Start again below.'{{else}}'Start again from the application.'{{end}};
  var timer,inflight=false,again=false;
  function later(ms){clearTimeout(timer);timer=setTimeout(tick,ms);}
  function tick(){
    if(done)return;
    if(inflight){again=true;return;}
    clearTimeout(timer);inflight=true;again=false;
    fetch('{{.Poll}}',{credentials:'same-origin',cache:'no-store'}).then(function(r){return r.json().catch(function(){return {};});}).then(function(j){
      inflight=false;if(done)return;
      if(j.status==='approved'&&j.redirect){
        var h='';try{h=new URL(j.redirect).hostname;}catch(e){}
        if(h==='localhost'||h==='127.0.0.1'||h==='[::1]'){showPaste(j.redirect);return;}
        finish('Approved. Returning to the application');window.location.replace(j.redirect);return;}
      if(j.status==='denied'){finish('Sign-in denied. No session was created. '+restart,true);return;}
      if(j.status==='expired'){finish('The approval expired. '+restart,true);return;}
      if(j.status==='unknown'||j.status==='rejected'||j.status==='error'){finish('This sign-in can no longer complete. '+restart,true);return;}
      later(again?0:2000);
    }).catch(function(){inflight=false;if(!done)later(again?0:4000);});
  }
  {{if not .Start}}timer=setTimeout(tick,{{if .Resume}}0{{else}}1500{{end}});{{end}}
})();
</script></main></body></html>`))

var errTmpl = template.Must(template.New("err").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>{{.Title}}</title>
<style>` + webui.Tokens + webui.Base + `main{max-width:32rem}</style>
</head><body><main><h1>{{.Title}}</h1><div class="card"><p role="alert">{{.Detail}}</p></div></main></body></html>`))

func (s *Server) pageHeaders(w http.ResponseWriter, nonce string) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	csp := "default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
	if nonce != "" {
		csp += "; script-src 'nonce-" + nonce + "'; connect-src 'self'"
	}
	h.Set("Content-Security-Policy", csp)
	h.Set("X-Frame-Options", "DENY")
}

func (s *Server) waitPage(w http.ResponseWriter, client, host, approvalURL, requestID, payloadSHA, lead, poll, cont string) {
	nonce := randomToken(16)
	href, newTab := signInLink(s.issuer, approvalURL, cont)
	qr, err := qrSVG(approvalURL)
	if err != nil {
		s.d.Log.Error("oauthas: render qr", "err", err)
		s.errorPage(w, http.StatusInternalServerError, "Something went wrong", "Try again in a moment.")
		return
	}
	var buf bytes.Buffer
	err = pageTmpl.Execute(&buf, map[string]any{
		"Client": client, "Host": host, "URL": approvalURL, "ID": requestID, "SHA": payloadSHA, "QR": template.HTML(qr), //nolint:gosec // generated here from a bit matrix
		"Nonce": nonce, "Poll": poll, "Lead": lead, "Href": href, "NewTab": newTab, "Restart": restartPath(poll),
	})
	if err != nil {
		s.d.Log.Error("oauthas: render page", "err", err)
		s.errorPage(w, http.StatusInternalServerError, "Something went wrong", "Try again in a moment.")
		return
	}
	s.pageHeaders(w, nonce)
	_, _ = w.Write(buf.Bytes())
}

// signInLink is where the passkey button goes when the ceremony cannot run on
// the sign-in page. An approver on this origin gets the same tab and a continue
// path, which it resolves on this origin to come back here. An approver on
// another origin cannot resolve that path, so the button opens it in a new tab
// and this page keeps polling.
func signInLink(issuer, approvalURL, cont string) (href string, newTab bool) {
	u, err := url.Parse(approvalURL)
	if err != nil || (u.Host != "" && u.Scheme+"://"+u.Host != issuer) {
		return approvalURL, true
	}
	return approvalURL + "?continue=" + url.QueryEscape(cont), false
}

// startPage is the sign-in page before any approval exists: the button and the
// phone code POST to start, which creates the approval, then carry on.
func (s *Server) startPage(w http.ResponseWriter, client, host, lead, csrf string) {
	nonce := randomToken(16)
	var buf bytes.Buffer
	if err := pageTmpl.Execute(&buf, map[string]any{
		"Client": client, "Host": host, "Nonce": nonce, "Poll": LoginPollPath, "Lead": lead,
		"Start": LoginPath, "CSRF": csrf, "Restart": LoginPath,
	}); err != nil {
		s.d.Log.Error("oauthas: render page", "err", err)
		s.errorPage(w, http.StatusInternalServerError, "Something went wrong", "Try again in a moment.")
		return
	}
	s.pageHeaders(w, nonce)
	_, _ = w.Write(buf.Bytes())
}

// resumePage is the sign-in page without its approve and QR cards. The
// approval page forwards here once a sign-in is approved in the same tab; it
// polls at once and goes on to the application or the dashboard.
func (s *Server) resumePage(w http.ResponseWriter, poll string) {
	nonce := randomToken(16)
	var buf bytes.Buffer
	if err := pageTmpl.Execute(&buf, map[string]any{
		"Resume": true, "Nonce": nonce, "Poll": poll, "Restart": restartPath(poll), "Lead": "Your sign-in was approved.",
	}); err != nil {
		s.d.Log.Error("oauthas: render page", "err", err)
		s.errorPage(w, http.StatusInternalServerError, "Something went wrong", "Try again in a moment.")
		return
	}
	s.pageHeaders(w, nonce)
	_, _ = w.Write(buf.Bytes())
}

func (s *Server) errorPage(w http.ResponseWriter, status int, title, detail string) {
	var buf bytes.Buffer
	_ = errTmpl.Execute(&buf, map[string]string{"Title": title, "Detail": detail})
	s.pageHeaders(w, "")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

// restartPath is where a failed sign-in starts again. A dashboard login
// restarts here; an OAuth sign-in can only restart from the application.
func restartPath(poll string) string {
	if poll == LoginPollPath {
		return LoginPath
	}
	return ""
}

// reusableHandle returns the polling handle in cookie when it names a live
// transaction that match accepts and whose approval is still pending, so a
// browser that starts the same sign-in again collapses onto the request it
// already has instead of creating another.
func (s *Server) reusableHandle(r *http.Request, cookie string, match func(store.AuthTxn) bool) (string, bool) {
	c, err := r.Cookie(cookie)
	if err != nil || c.Value == "" {
		return "", false
	}
	txn, err := s.d.Store.GetAuthTxn(r.Context(), store.HashSecret(c.Value), s.d.Now())
	if err != nil || !match(txn) {
		return "", false
	}
	st, err := s.d.Approver.Status(r.Context(), txn.RequestID)
	if err != nil || st.Status != "pending" {
		return "", false
	}
	return c.Value, true
}

// tooManySignIns reports whether err is the approver refusing a sign-in
// because too many are already waiting.
func tooManySignIns(err error) bool {
	var ae *api.Error
	return errors.As(err, &ae) && ae.Status == http.StatusTooManyRequests
}

const tooManyDetail = "Too many sign-ins are waiting for approval. Approve one, or wait a few minutes for them to expire, then try again."
