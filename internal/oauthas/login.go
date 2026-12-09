package oauthas

import (
	"crypto/subtle"
	"net/http"
	"net/url"
	"time"

	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/approver/api"
	"github.com/change-fabric/moose/internal/workspace/session"
)

// Dashboard login. The Google connect page sits behind a dashboard session, and
// the only way to get one is the same passkey approval the OAuth login uses: a
// dashboard-session request to the approver, bound to a secret polling handle
// the browser holds in a cookie. When the receipt verifies, the poll mints the
// workspace session instead of an authorization code.
const (
	// LoginPath starts a dashboard login; LoginPollPath is polled by its page.
	LoginPath     = "/connect/login"
	LoginPollPath = "/connect/login/poll"
	// LoginContinuePath is where the approval page sends a dashboard login
	// approved in this tab; it finishes the login like the wait page does.
	LoginContinuePath = "/connect/login/continue"
	// DashboardCookie is the shared workspace session cookie (moose_ws) a
	// dashboard login mints. Both Lambdas read it; moose_session is retired.
	DashboardCookie = session.CookieName
	// DashboardClientID names the dashboard in the approval the phone shows.
	// Dynamically registered clients never get this id.
	DashboardClientID = "moose-dashboard"
	// DashboardTTL is the session's idle window; it slides on use up to 12 h.
	DashboardTTL = session.IdleTTL
	// connectPath is where a completed login lands.
	connectPath = "/connect/google"

	loginCookie = "moose_login_txn"
	// loginCSRFCookie and loginCSRFHeader carry the double-submit token that
	// a sign-in start must present.
	loginCSRFCookie = "moose_login_csrf"
	loginCSRFHeader = "X-Moose-CSRF"
)

// loginPage renders the dashboard sign-in page. It creates nothing: a visit,
// a crawler or a link preview leaves no approval behind. The Sign in button
// (or the phone code) POSTs to loginStart, which creates the approval and the
// page goes straight on into the passkey ceremony, so it is still one tap.
func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	token := ""
	if c, err := r.Cookie(loginCSRFCookie); err == nil && len(c.Value) >= 32 {
		token = c.Value
	} else {
		token = randomToken(32)
	}
	http.SetCookie(w, &http.Cookie{
		Name: loginCSRFCookie, Value: token, Path: LoginPath, MaxAge: int(TxnTTL / time.Second),
		HttpOnly: true, Secure: !s.d.InsecureCookies, SameSite: http.SameSiteStrictMode,
	})
	s.startPage(w, "moose dashboard", s.host(), "You are signing in to the moose dashboard to connect email accounts.", token)
}

// loginStart creates the dashboard-session approval for an explicit Sign in.
// It needs this origin's Origin header and the page's CSRF token, and is rate
// limited per IP and in total. A browser that already has a pending sign-in
// gets that one back instead of a new one.
func (s *Server) loginStart(w http.ResponseWriter, r *http.Request) {
	if !s.sameOriginPost(r) {
		writeJSON(w, http.StatusForbidden, startError{Error: "forbidden", Message: "Reload the sign-in page and try again."})
		return
	}
	handle, reused := s.reusableHandle(r, loginCookie, func(t store.AuthTxn) bool { return t.ClientID == DashboardClientID })
	if !reused {
		if !s.signIns.allow(clientIP(r), s.d.Now()) {
			w.Header().Set("Retry-After", "600")
			writeJSON(w, http.StatusTooManyRequests, startError{Error: "too_many_sign_ins", Message: tooManyDetail})
			return
		}
		handle = randomToken(32)
	}
	host := s.host()
	hash := store.HashSecret(handle)
	payload, err := api.Canonical(mustJSON(api.DashboardSessionPayload{
		Owner: s.d.Owner, ClientID: DashboardClientID, ClientName: "moose dashboard (connect email accounts)",
		RedirectURIHost: host, TxnHash: hash,
	}))
	if err != nil {
		s.d.Log.Error("oauthas: canonical login payload", "err", err)
		writeJSON(w, http.StatusInternalServerError, startError{Error: "internal", Message: "Something went wrong. Try again in a moment."})
		return
	}
	wantSHA := api.SHA256(payload)
	resp, _, err := s.d.Approver.Create(r.Context(), api.CreateBody{
		IdempotencyKey: "dashboard-txn-" + hash, Kind: api.KindDashboardSession, Payload: payload,
	})
	if tooManySignIns(err) {
		w.Header().Set("Retry-After", "600")
		writeJSON(w, http.StatusTooManyRequests, startError{Error: "too_many_sign_ins", Message: tooManyDetail})
		return
	}
	if err != nil || resp.PayloadSHA256 != wantSHA || resp.RequestID == "" || resp.ApprovalURL == "" {
		s.d.Log.Error("oauthas: create login approval", "err", err, "hash_matches", resp.PayloadSHA256 == wantSHA)
		writeJSON(w, http.StatusBadGateway, startError{Error: "approver_unavailable", Message: "The approval service did not answer. Try again in a moment."})
		return
	}
	if !reused {
		if err := s.d.Store.PutAuthTxn(r.Context(), store.AuthTxn{
			Hash: hash, Owner: s.d.Owner, ClientID: DashboardClientID, RedirectURI: connectPath,
			RequestID: resp.RequestID, PayloadSHA256: wantSHA, Expires: s.d.Now().Add(TxnTTL),
		}); err != nil {
			s.d.Log.Error("oauthas: store login txn", "err", err)
			writeJSON(w, http.StatusInternalServerError, startError{Error: "internal", Message: "Something went wrong. Try again in a moment."})
			return
		}
		http.SetCookie(w, &http.Cookie{
			Name: loginCookie, Value: handle, Path: LoginPath, MaxAge: int(TxnTTL / time.Second),
			HttpOnly: true, Secure: !s.d.InsecureCookies, SameSite: http.SameSiteLaxMode,
		})
	}
	qr, err := qrSVG(resp.ApprovalURL)
	if err != nil {
		s.d.Log.Error("oauthas: render qr", "err", err)
		qr = ""
	}
	href, newTab := signInLink(s.issuer, resp.ApprovalURL, LoginContinuePath)
	writeJSON(w, http.StatusOK, startResponse{
		RequestID: resp.RequestID, PayloadSHA256: wantSHA, ApprovalURL: resp.ApprovalURL, Href: href, NewTab: newTab, QR: qr,
	})
}

type startResponse struct {
	RequestID     string `json:"request_id"`
	PayloadSHA256 string `json:"payload_sha256"`
	ApprovalURL   string `json:"approval_url"`
	Href          string `json:"href"`
	NewTab        bool   `json:"new_tab"`
	QR            string `json:"qr,omitempty"`
}

type startError struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}

// sameOriginPost checks a sign-in start came from this origin's own page: the
// Origin header must be the issuer, Sec-Fetch-Site (when sent) same-origin,
// and the CSRF header must equal the cookie the page was served with.
func (s *Server) sameOriginPost(r *http.Request) bool {
	if r.Header.Get("Origin") != s.issuer {
		return false
	}
	if sfs := r.Header.Get("Sec-Fetch-Site"); sfs != "" && sfs != "same-origin" {
		return false
	}
	c, err := r.Cookie(loginCSRFCookie)
	h := r.Header.Get(loginCSRFHeader)
	return err == nil && len(c.Value) >= 32 && subtle.ConstantTimeCompare([]byte(c.Value), []byte(h)) == 1
}

func (s *Server) host() string {
	if u, err := url.Parse(s.issuer); err == nil {
		return u.Host
	}
	return ""
}

// loginPoll completes a dashboard login once the approver has approved it and
// the receipt verifies. It answers with the connect page to go to and sets the
// dashboard session cookie, whose value exists only here and, hashed, in the
// store.
func (s *Server) loginPoll(w http.ResponseWriter, r *http.Request) {
	txn, ok := s.completeTxn(w, r, loginCookie, LoginPath, true)
	if !ok {
		return
	}
	if s.d.Guard == nil {
		s.d.Log.Error("oauthas: no workspace session guard configured")
		writeJSON(w, http.StatusInternalServerError, pollResponse{Status: "error"})
		return
	}
	if _, err := s.d.Guard.Start(w, r, txn.Owner); err != nil {
		s.d.Log.Error("oauthas: mint workspace session", "err", err)
		writeJSON(w, http.StatusInternalServerError, pollResponse{Status: "error"})
		return
	}
	s.clearCookie(w, loginCookie, LoginPath)
	writeJSON(w, http.StatusOK, pollResponse{Status: "approved", Redirect: txn.RedirectURI})
}
