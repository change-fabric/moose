package pages

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/accounts/envelope"
	"github.com/change-fabric/moose/internal/accounts/store/sqlite"
	"github.com/change-fabric/moose/internal/approver/api"
	"github.com/change-fabric/moose/internal/approver/receipt"
	"github.com/change-fabric/moose/internal/approver/store"
	"github.com/change-fabric/moose/internal/approver/webauthn"
	"github.com/change-fabric/moose/internal/approver/webauthn/webauthntest"
	"github.com/change-fabric/moose/internal/workspace/session"
	"github.com/go-webauthn/webauthn/protocol"
)

const (
	testRPID   = "moose.example.org"
	testOrigin = "https://moose.example.org"
	testOwner  = "pat"
)

var testNow = time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)

type rig struct {
	t       *testing.T
	b       *sqlite.Backend
	st      *store.Store
	handler http.Handler
	srv     *Server
	client  *api.Client
	auth    *webauthntest.Authenticator
	cookies []*http.Cookie
}

type memRevocations struct {
	mu   sync.Mutex
	rows map[string]time.Time
}

func (m *memRevocations) Revoked(_ context.Context, sid string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.rows[sid]
	return ok, nil
}

func (m *memRevocations) Revoke(_ context.Context, sid string, until time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rows[sid] = until
	return nil
}

func newRig(t *testing.T) *rig {
	t.Helper()
	b, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "approver.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	seal, err := envelope.NewLocal(key)
	if err != nil {
		t.Fatal(err)
	}
	clock := func() time.Time { return testNow }
	st := store.NewWithClock(b, seal, clock)
	signer, err := receipt.GenerateLocalSigner()
	if err != nil {
		t.Fatal(err)
	}
	wa, err := webauthn.New(webauthn.Config{RPID: testRPID, Origin: testOrigin}, st, clock)
	if err != nil {
		t.Fatal(err)
	}
	secret := []byte(strings.Repeat("s3cret-", 8))
	mgr, err := session.NewManager(secret)
	if err != nil {
		t.Fatal(err)
	}
	mgr.Now = clock
	rev := &memRevocations{rows: map[string]time.Time{}}
	guard := &session.Guard{Manager: mgr, Revocations: &session.Remote{
		BaseURL: testOrigin, Secret: secret, Now: clock,
		HTTP: &http.Client{Transport: rt{session.ServiceHandler(rev, secret, clock, nil)}},
	}}
	mux := http.NewServeMux()
	mux.Handle(api.Prefix, (&api.Server{Store: st, Owner: testOwner, BaseURL: testOrigin, Secret: secret, Now: clock}).Handler())
	srv := &Server{
		Store: st, WebAuthn: wa, Signer: signer, RPID: testRPID, Origin: testOrigin, Owner: testOwner,
		Guard: guard, Now: clock,
	}
	mux.Handle("/approve/", srv.Handler())
	return &rig{t: t, b: b, st: st, handler: mux, srv: srv, auth: webauthntest.New(testRPID, testOrigin), client: &api.Client{
		BaseURL: testOrigin, Secret: secret, Now: clock,
		HTTP: &http.Client{Transport: rt{mux}},
	}}
}

type rt struct{ h http.Handler }

func (t rt) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	t.h.ServeHTTP(rec, r)
	return rec.Result(), nil
}

func (r *rig) do(method, path, origin string, body []byte) *httptest.ResponseRecorder {
	r.t.Helper()
	req := httptest.NewRequest(method, testOrigin+path, bytes.NewReader(body))
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	req.Header.Set("Content-Type", "application/json")
	for _, c := range r.cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	r.handler.ServeHTTP(rec, req)
	return rec
}

func (r *rig) enableRequest(key string) string {
	r.t.Helper()
	payload, _ := json.Marshal(api.SendEnablePayload{Owner: testOwner, AccountID: "acc_work", FromAddress: "alice@example.com"})
	preview, _ := json.Marshal(api.Preview{Action: "Enable sending", AccountID: "acc_work", Nickname: "Work", FromAddress: "alice@example.com", DisplayName: "Alice"})
	resp, _, err := r.client.Create(context.Background(), api.CreateBody{IdempotencyKey: key, Kind: api.KindAccountSendEnable, Payload: payload, Preview: preview})
	if err != nil {
		r.t.Fatal(err)
	}
	return resp.RequestID
}

// A pending request renders its own page with the strict CSP, and a state poll
// reports it without leaking content.
func TestApprovalPageAndStatePoll(t *testing.T) {
	r := newRig(t)
	id := r.enableRequest("k1")

	page := r.do(http.MethodGet, "/approve/r/"+id, "", nil)
	if page.Code != http.StatusOK {
		t.Fatalf("page: %d", page.Code)
	}
	for _, want := range []string{"Enable sending", `data-id="` + id + `"`, "alice@example.com"} {
		if !strings.Contains(page.Body.String(), want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	csp := page.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "default-src 'none'") || !strings.Contains(csp, "frame-ancestors 'none'") || page.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("weak headers: csp=%q", csp)
	}

	st := r.do(http.MethodGet, "/approve/r/"+id+"/state", "", nil)
	if st.Code != http.StatusOK || strings.TrimSpace(st.Body.String()) != `{"state":"pending"}` {
		t.Errorf("state: %d %s", st.Code, st.Body)
	}
}

// The page may load one picture, the sending account's logo, and only while it
// shows one: not beside a look-alike address, but beside another of the
// owner's accounts that only shares the display name and wears another
// picture. The letter is there either way, for when the logo does not load.
func TestApprovalPageAllowsOnlyTheAccountsLogo(t *testing.T) {
	r := newRig(t)
	create := func(key, logo string, siblings ...api.Sibling) string {
		payload, _ := json.Marshal(api.SendEnablePayload{Owner: testOwner, AccountID: "acc_work", FromAddress: "alice@example.com"})
		preview, _ := json.Marshal(api.Preview{Action: "Enable sending", AccountID: "acc_work", Nickname: "Work", FromAddress: "alice@example.com", DisplayName: "Alice Doe", Logo: logo, LogoSHA256: "sha-ours", Siblings: siblings})
		resp, _, err := r.client.Create(context.Background(), api.CreateBody{IdempotencyKey: key, Kind: api.KindAccountSendEnable, Payload: payload, Preview: preview})
		if err != nil {
			t.Fatal(err)
		}
		return resp.RequestID
	}
	const path = "/connect/api/accounts/acc_work/logo/"
	for _, c := range []struct{ name, id, logo, img string }{
		{"logo", create("k1", "logo1"), path + "logo1", " img-src " + testOrigin + path + "logo1;"},
		{"no logo", create("k2", ""), "", ""},
		{"look-alike", create("k3", "logo1", api.Sibling{AccountID: "acc_two", Nickname: "Other", Address: "a1ice@example.com"}), "", ""},
		{"same name", create("k5", "logo1", api.Sibling{AccountID: "acc_ms", Nickname: "Contoso", Address: "alice@contoso.example", DisplayName: "Alice Doe", HasLogo: true, LogoSHA256: "sha-theirs"}),
			path + "logo1", " img-src " + testOrigin + path + "logo1;"},
		{"same name and picture", create("k6", "logo1", api.Sibling{AccountID: "acc_ms", Nickname: "Contoso", Address: "alice@contoso.example", DisplayName: "Alice Doe", HasLogo: true, LogoSHA256: "sha-ours"}), "", ""},
		// An id cannot end the directive and start another.
		{"hostile id", create("k4", "x; script-src *"), path + "x%3B%20script-src%20%2A", " img-src " + testOrigin + path + "x%3B%20script-src%20%2A;"},
	} {
		page := r.do(http.MethodGet, "/approve/r/"+c.id, "", nil)
		body, csp := page.Body.String(), page.Header().Get("Content-Security-Policy")
		_, rest, _ := strings.Cut(csp, "connect-src 'self';")
		if want := c.img + " base-uri 'none'; form-action 'none'; frame-ancestors 'none'"; rest != want {
			t.Errorf("%s: policy %q, want it to end %q", c.name, csp, want)
		}
		if got := strings.Contains(body, `<img id="logo" src="`+c.logo+`" alt="Account logo">`); got != (c.logo != "") || strings.Contains(body, "<img") != (c.logo != "") {
			t.Errorf("%s: the picture on the page is wrong", c.name)
		}
		if !strings.Contains(body, `<span aria-hidden="true">W</span>`) {
			t.Errorf("%s: the page lacks the account's letter", c.name)
		}
	}
}

func TestUnknownRequestIs404OnPageAndState(t *testing.T) {
	r := newRig(t)
	if c := r.do(http.MethodGet, "/approve/r/nope", "", nil).Code; c != http.StatusNotFound {
		t.Errorf("page: %d", c)
	}
	if c := r.do(http.MethodGet, "/approve/r/nope/state", "", nil).Code; c != http.StatusNotFound {
		t.Errorf("state: %d", c)
	}
}

// Every state-changing route refuses a request from another origin before it
// reads anything.
func TestStateChangingRoutesRefuseForeignOrigin(t *testing.T) {
	r := newRig(t)
	id := r.enableRequest("k2")
	for _, p := range []string{
		"/approve/r/" + id + "/begin", "/approve/r/" + id + "/finish",
		"/approve/register/tok/begin", "/approve/register/tok/finish",
		"/approve/queue/login/begin", "/approve/queue/login/finish", "/approve/queue/signout",
	} {
		for _, origin := range []string{"", "https://evil.example"} {
			rec := r.do(http.MethodPost, p, origin, []byte(`{}`))
			if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "bad_origin") {
				t.Errorf("POST %s origin %q: %d %s", p, origin, rec.Code, rec.Body)
			}
		}
	}
}

// A same-origin begin with no enrolled passkey or a bad body is refused, and
// nothing is decided.
func TestBeginAndFinishRefuseBadInput(t *testing.T) {
	r := newRig(t)
	id := r.enableRequest("k3")
	for _, p := range []string{"/approve/r/" + id + "/begin", "/approve/r/" + id + "/finish"} {
		for _, body := range []string{``, `not json`, `{"action":"approve"}`} {
			rec := r.do(http.MethodPost, p, testOrigin, []byte(body))
			if rec.Code < 400 {
				t.Errorf("POST %s %q: %d, want a refusal", p, body, rec.Code)
			}
		}
	}
	if got := r.do(http.MethodGet, "/approve/r/"+id+"/state", "", nil).Body.String(); !strings.Contains(got, "pending") {
		t.Errorf("a refused begin changed the request: %s", got)
	}
	if c := r.do(http.MethodPost, "/approve/r/nope/begin", testOrigin, []byte(`{"action":"approve","items":[{"id":"nope","payload_sha256":"x"}]}`)).Code; c != http.StatusNotFound {
		t.Errorf("begin on an unknown id: %d", c)
	}
}

func TestRegistrationRoutes(t *testing.T) {
	r := newRig(t)
	if rec := r.do(http.MethodGet, "/approve/register/bogus", "", nil); rec.Code != http.StatusOK && rec.Code != http.StatusNotFound && rec.Code != http.StatusGone {
		t.Errorf("a bogus token page: %d", rec.Code)
	}
	if rec := r.do(http.MethodPost, "/approve/register/bogus/begin", testOrigin, nil); rec.Code < 400 {
		t.Errorf("begin with a bogus token: %d", rec.Code)
	}
	if rec := r.do(http.MethodPost, "/approve/register/bogus/finish", testOrigin, []byte(`{}`)); rec.Code < 400 {
		t.Errorf("finish with a bogus token: %d", rec.Code)
	}

	tok := store.NewToken()
	if err := r.st.CreateEnrollToken(context.Background(), store.EnrollToken{Hash: store.Hash(tok), Owner: testOwner, Expires: testNow.Add(store.EnrollTTL)}); err != nil {
		t.Fatal(err)
	}
	if rec := r.do(http.MethodGet, "/approve/register/"+tok, "", nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "passkey") {
		t.Errorf("a live token page: %d", rec.Code)
	}
	rec := r.do(http.MethodPost, "/approve/register/"+tok+"/begin", testOrigin, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "publicKey") {
		t.Errorf("a live token begin: %d %s", rec.Code, rec.Body)
	}
}

// Signed out, the queue shows only the sign-in and every queue API answers 401.
func TestQueueSignedOut(t *testing.T) {
	r := newRig(t)
	for _, p := range []string{"/approve/queue", "/approve/queue/history"} {
		rec := r.do(http.MethodGet, p, "", nil)
		if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "Sign in to moose") || strings.Contains(rec.Body.String(), "Approve all") {
			t.Errorf("GET %s signed out: %d", p, rec.Code)
		}
	}
	for _, p := range []string{"queue", "version", "history", "history/x"} {
		if rec := r.do(http.MethodGet, apiPrefix+p, "", nil); rec.Code != http.StatusUnauthorized {
			t.Errorf("GET %s%s signed out: %d", apiPrefix, p, rec.Code)
		}
	}
	for _, p := range []string{"bulk/begin", "bulk/finish"} {
		if rec := r.do(http.MethodPost, apiPrefix+p, testOrigin, []byte(`{}`)); rec.Code != http.StatusUnauthorized && rec.Code != http.StatusForbidden {
			t.Errorf("POST %s%s signed out: %d", apiPrefix, p, rec.Code)
		}
	}
	if rec := r.do(http.MethodPost, "/approve/queue/signout", testOrigin, nil); rec.Code >= 500 {
		t.Errorf("sign-out signed out: %d", rec.Code)
	}
	if rec := r.do(http.MethodPost, "/approve/queue/login/begin", testOrigin, nil); rec.Code >= 500 {
		t.Errorf("login begin with no passkey: %d %s", rec.Code, rec.Body)
	}
}

func (r *rig) enroll() {
	r.t.Helper()
	tok := store.NewToken()
	if err := r.st.CreateEnrollToken(context.Background(), store.EnrollToken{Hash: store.Hash(tok), Owner: testOwner, Expires: testNow.Add(store.EnrollTTL)}); err != nil {
		r.t.Fatal(err)
	}
	begin := r.do(http.MethodPost, "/approve/register/"+tok+"/begin", testOrigin, nil)
	var creation protocol.CredentialCreation
	if err := json.Unmarshal(begin.Body.Bytes(), &creation); err != nil {
		r.t.Fatal(err)
	}
	if fin := r.do(http.MethodPost, "/approve/register/"+tok+"/finish", testOrigin, r.auth.Register(&creation)); fin.Code != http.StatusOK {
		r.t.Fatalf("enroll finish: %d %s", fin.Code, fin.Body)
	}
}

// decide runs begin and finish for one request with the virtual passkey.
func (r *rig) decide(id, action string) *httptest.ResponseRecorder {
	r.t.Helper()
	req, err := r.st.GetRequest(context.Background(), id)
	if err != nil {
		r.t.Fatal(err)
	}
	in := map[string]any{"action": action, "items": []store.BoundItem{{ID: id, PayloadSHA256: req.PayloadSHA256}}}
	if action == "approve" {
		in["confirm_from"] = []string{req.AccountID}
	}
	b, _ := json.Marshal(in)
	begin := r.do(http.MethodPost, "/approve/r/"+id+"/begin", testOrigin, b)
	if begin.Code != http.StatusOK {
		r.t.Fatalf("begin: %d %s", begin.Code, begin.Body)
	}
	var ca protocol.CredentialAssertion
	if err := json.Unmarshal(begin.Body.Bytes(), &ca); err != nil {
		r.t.Fatal(err)
	}
	return r.do(http.MethodPost, "/approve/r/"+id+"/finish", testOrigin, r.auth.Assert(&ca))
}

func TestApproveAndDenyWithAPasskey(t *testing.T) {
	r := newRig(t)
	r.enroll()
	ok, no := r.enableRequest("ka"), r.enableRequest("kb")
	if rec := r.decide(ok, "approve"); rec.Code != http.StatusOK {
		t.Fatalf("approve: %d %s", rec.Code, rec.Body)
	}
	if rec := r.decide(no, "deny"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "denied") {
		t.Fatalf("deny: %d %s", rec.Code, rec.Body)
	}
	for id, want := range map[string]string{ok: "approved", no: "denied"} {
		if got := r.do(http.MethodGet, "/approve/r/"+id+"/state", "", nil).Body.String(); !strings.Contains(got, want) {
			t.Errorf("%s: state %s, want %s", id, got, want)
		}
		if page := r.do(http.MethodGet, "/approve/r/"+id, "", nil); strings.Contains(page.Body.String(), `id="approve"`) {
			t.Errorf("%s: a decided request is still decidable", id)
		}
	}
	if rec := r.decide2(ok); rec.Code != http.StatusConflict {
		t.Errorf("deciding twice: %d", rec.Code)
	}
}

// decide2 begins on an already decided request.
func (r *rig) decide2(id string) *httptest.ResponseRecorder {
	b, _ := json.Marshal(map[string]any{"action": "approve", "items": []store.BoundItem{{ID: id, PayloadSHA256: "x"}}})
	return r.do(http.MethodPost, "/approve/r/"+id+"/begin", testOrigin, b)
}

func (r *rig) login() {
	r.t.Helper()
	begin := r.do(http.MethodPost, "/approve/queue/login/begin", testOrigin, nil)
	if begin.Code != http.StatusOK {
		r.t.Fatalf("login begin: %d %s", begin.Code, begin.Body)
	}
	var ca protocol.CredentialAssertion
	if err := json.Unmarshal(begin.Body.Bytes(), &ca); err != nil {
		r.t.Fatal(err)
	}
	fin := r.do(http.MethodPost, "/approve/queue/login/finish", testOrigin, r.auth.Assert(&ca))
	if fin.Code != http.StatusOK {
		r.t.Fatalf("login finish: %d %s", fin.Code, fin.Body)
	}
	r.cookies = fin.Result().Cookies()
}

func TestQueueSignedIn(t *testing.T) {
	r := newRig(t)
	if rec := r.do(http.MethodPost, "/approve/queue/login/begin", testOrigin, nil); rec.Code != http.StatusConflict {
		t.Fatalf("login with no passkey: %d", rec.Code)
	}
	r.enroll()
	id := r.enableRequest("kq")
	r.login()

	q := r.do(http.MethodGet, "/approve/queue", "", nil)
	if q.Code != http.StatusOK || !strings.Contains(q.Body.String(), id) {
		t.Fatalf("queue: %d, lacks the pending request", q.Code)
	}
	if rec := r.do(http.MethodGet, "/approve/queue/history", "", nil); rec.Code != http.StatusOK {
		t.Errorf("history page: %d", rec.Code)
	}
	for _, p := range []string{"queue", "version", "history"} {
		if rec := r.do(http.MethodGet, apiPrefix+p, "", nil); rec.Code != http.StatusOK {
			t.Errorf("GET %s%s signed in: %d %s", apiPrefix, p, rec.Code, rec.Body)
		}
	}
	for _, p := range []string{"history/" + id} {
		rec := r.do(http.MethodGet, apiPrefix+p, "", nil)
		if rec.Code >= 500 || rec.Code == http.StatusUnauthorized {
			t.Errorf("GET %s%s signed in: %d %s", apiPrefix, p, rec.Code, rec.Body)
		}
	}
	if rec := r.do(http.MethodPost, apiPrefix+"bulk/begin", testOrigin, []byte(`{"items":[]}`)); rec.Code >= 500 {
		t.Errorf("bulk begin: %d %s", rec.Code, rec.Body)
	}
	if rec := r.do(http.MethodPost, apiPrefix+"bulk/finish", testOrigin, []byte(`{}`)); rec.Code >= 500 {
		t.Errorf("bulk finish: %d %s", rec.Code, rec.Body)
	}
	so := r.do(http.MethodPost, "/approve/queue/signout", testOrigin, nil)
	if so.Code != http.StatusOK {
		t.Fatalf("sign-out: %d %s", so.Code, so.Body)
	}
}

// A bundle link's select reaches the queue API: the owner's pending id is
// selected, the rest unknown, and nothing is decided.
func TestQueueAPISelectionReportsEachID(t *testing.T) {
	r := newRig(t)
	r.enroll()
	id := r.enableRequest("ks")
	r.login()
	rec := r.do(http.MethodGet, apiPrefix+"queue?select="+id+",nope", "", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"id":"`+id+`","status":"selected"`) || !strings.Contains(rec.Body.String(), `"id":"nope","status":"unknown"`) {
		t.Fatalf("queue?select = %d %s", rec.Code, rec.Body)
	}
	if rec := r.do(http.MethodGet, apiPrefix+"queue", "", nil); strings.Contains(rec.Body.String(), `"selection"`) {
		t.Errorf("a plain queue read carries a selection: %s", rec.Body)
	}
}

// The state of an approved send carries what became of it, so the approved
// page can follow it; any other request carries none.
func TestStateReportsExecution(t *testing.T) {
	past, future := testNow.Add(-time.Minute), testNow.Add(time.Minute)
	for _, c := range []struct {
		name string
		req  store.Request
		want string
	}{
		{"approved, nothing reported", store.Request{Kind: api.KindEmailSend, Status: store.StatusApproved}, ExecWaitingForAgent},
		{"consumed, nothing reported", store.Request{Kind: api.KindEmailSend, Status: store.StatusConsumed}, ExecSending},
		{"executing", store.Request{Kind: api.KindEmailSend, Status: store.StatusConsumed, Outcome: store.OutcomeExecuting}, ExecSending},
		{"sent", store.Request{Kind: api.KindEmailSend, Status: store.StatusConsumed, Outcome: store.OutcomeSent}, ExecSent},
		{"failed", store.Request{Kind: api.KindEmailSend, Status: store.StatusApproved, Outcome: store.OutcomeFailed}, ExecFailed},
		{"batch sent", store.Request{Kind: api.KindEmailSendBatch, Status: store.StatusConsumed, Outcome: store.OutcomeSent}, ExecSent},
		{"uncertain is not failed", store.Request{Kind: api.KindEmailSend, Status: store.StatusConsumed, Outcome: store.OutcomeUncertain, OutcomeSeq: 3}, ExecUncertain},
		{"refused at the hourly cap can still be sent", store.Request{Kind: api.KindEmailSend, Status: store.StatusApproved, Outcome: store.OutcomeFailed, OutcomeReason: "rate_limited"}, ExecRetrying},
		{"refused by a send block can still be sent", store.Request{Kind: api.KindEmailSend, Status: store.StatusApproved, Outcome: store.OutcomeFailed, OutcomeReason: "blocked"}, ExecRetrying},
		{"waiting for an enable keeps following", store.Request{Kind: api.KindEmailSend, Status: store.StatusApproved, Outcome: store.OutcomeFailed, OutcomeReason: "waiting_for_enable", ApprovalExpires: &future}, ExecWaitingForEnable},
		{"waiting for an enable past the approval's expiry", store.Request{Kind: api.KindEmailSend, Status: store.StatusApproved, Outcome: store.OutcomeFailed, OutcomeReason: "waiting_for_enable", ApprovalExpires: &past}, ExecExpired},
		{"an invalid receipt stays failed", store.Request{Kind: api.KindEmailSend, Status: store.StatusApproved, Outcome: store.OutcomeFailed, OutcomeReason: "receipt_invalid"}, ExecFailed},
		{"a claimed send that failed stays failed", store.Request{Kind: api.KindEmailSend, Status: store.StatusConsumed, Outcome: store.OutcomeFailed, OutcomeSeq: 2, OutcomeReason: "rate_limited"}, ExecFailed},
		{"dry run is terminal", store.Request{Kind: api.KindEmailSend, Status: store.StatusConsumed, Outcome: store.OutcomeWouldSend, OutcomeSeq: 1}, ExecWouldSend},
		{"retryable refusal past the approval's expiry", store.Request{Kind: api.KindEmailSend, Status: store.StatusApproved, Outcome: store.OutcomeFailed, OutcomeReason: "rate_limited", ApprovalExpires: &past}, ExecExpired},
		{"retryable refusal before the approval's expiry", store.Request{Kind: api.KindEmailSend, Status: store.StatusApproved, Outcome: store.OutcomeFailed, OutcomeReason: "blocked", ApprovalExpires: &future}, ExecRetrying},
		{"never claimed past the approval's expiry", store.Request{Kind: api.KindEmailSend, Status: store.StatusApproved, ApprovalExpires: &past}, ExecExpired},
		{"a consumed send is past expiry but claimed", store.Request{Kind: api.KindEmailSend, Status: store.StatusConsumed, ApprovalExpires: &past}, ExecSending},
		{"expired outcome", store.Request{Kind: api.KindEmailSend, Status: store.StatusApproved, Outcome: store.OutcomeExpired}, ExecExpired},
		{"pending", store.Request{Kind: api.KindEmailSend, Status: store.StatusPending}, ""},
		{"denied", store.Request{Kind: api.KindEmailSend, Status: store.StatusDenied}, ""},
		{"an enable is not a send", store.Request{Kind: api.KindAccountSendEnable, Status: store.StatusApproved}, ""},
	} {
		if got := execution(c.req, testNow); got != c.want {
			t.Errorf("%s: execution = %q, want %q", c.name, got, c.want)
		}
	}
	r := newRig(t)
	r.enroll()
	id := r.enableRequest("kx")
	if rec := r.decide(id, "approve"); rec.Code != http.StatusOK {
		t.Fatalf("approve: %d %s", rec.Code, rec.Body)
	}
	if got := r.do(http.MethodGet, "/approve/r/"+id+"/state", "", nil).Body.String(); strings.Contains(got, "execution") {
		t.Errorf("an approved enable reports an execution: %s", got)
	}
}

// Every row of a batch's truth table: the children's states, whether the
// batch's own receipt lapsed, what the page is told, and that polling goes on
// exactly while some child can still change.
func TestStateBatchTruthTable(t *testing.T) {
	for _, c := range []struct {
		name          string
		children      []string
		parentLapsed  bool
		want          string
		counts        string // sent/dry_run/not_sent for a partial result
		wantRetryable bool   // 200 with execution; false only for the error rows
	}{
		{"all sent", []string{"sent", "sent"}, false, ExecSent, "", true},
		{"all dry run", []string{"would_send", "would_send"}, false, ExecWouldSend, "", true},
		{"sent and dry run is partial", []string{"sent", "would_send"}, false, ExecPartial, "1,1,0", true},
		{"sent and failed is partial", []string{"sent", "failed"}, false, ExecPartial, "1,0,1", true},
		{"sent and expired is partial", []string{"sent", "expired"}, false, ExecPartial, "1,0,1", true},
		{"sent and lapsed is partial even if the batch lapsed", []string{"sent", "lapsed"}, true, ExecPartial, "1,0,1", true},
		{"dry run and lapsed is partial", []string{"would_send", "lapsed"}, true, ExecPartial, "0,1,1", true},
		{"failed and expired is failed", []string{"failed", "expired"}, false, ExecFailed, "", true},
		{"all failed", []string{"failed", "failed"}, false, ExecFailed, "", true},
		{"all expired", []string{"expired", "expired"}, false, ExecExpired, "", true},
		{"all lapsed", []string{"lapsed", "lapsed"}, true, ExecExpired, "", true},
		{"uncertain wins over sent", []string{"uncertain", "sent"}, false, ExecUncertain, "", true},
		{"uncertain wins over failed", []string{"uncertain", "failed"}, false, ExecUncertain, "", true},
		{"a child still sending outranks uncertain", []string{"uncertain", "sending"}, false, ExecSending, "", true},
		{"a child still waiting outranks uncertain", []string{"uncertain", "waiting"}, false, ExecSending, "", true},
		{"sent and sending", []string{"sent", "sending"}, false, ExecSending, "", true},
		{"sent and retrying", []string{"sent", "retrying"}, false, ExecSending, "", true},
		{"failed and sending", []string{"failed", "sending"}, false, ExecSending, "", true},
		{"sending beside a lapsed child, batch lapsed", []string{"sending", "lapsed"}, true, ExecSending, "", true},
		{"retrying only", []string{"retrying", "retrying"}, false, ExecSending, "", true},
		{"sent and waiting", []string{"sent", "waiting"}, false, ExecSending, "", true},
		{"all waiting", []string{"waiting", "waiting"}, false, ExecWaitingForAgent, "", true},
		{"all waiting for enable", []string{"enable", "enable"}, false, ExecWaitingForEnable, "", true},
		{"sent and waiting for enable keeps polling", []string{"sent", "enable"}, false, ExecSending, "", true},
		{"failed and waiting for enable keeps polling", []string{"failed", "enable"}, false, ExecSending, "", true},
		{"a child past retention is skipped", []string{"sent", "gone"}, false, ExecSent, "", true},
		{"only unreadable children wait for the agent", []string{"gone"}, false, ExecWaitingForAgent, "", true},
		{"only unreadable children, batch lapsed", []string{"gone"}, true, ExecExpired, "", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			ctx := context.Background()
			mk := func(id, kind string, payload []byte, lapsed bool) {
				_, _, err := r.st.CreateRequest(ctx, store.Request{ID: id, Owner: testOwner, Kind: kind, IdempotencyKey: id, PayloadSHA256: strings.Repeat("ab", 32),
					Payload: payload, Created: testNow, Expires: testNow.Add(time.Hour)}, []byte(`{}`))
				if err != nil {
					t.Fatal(err)
				}
				exp := testNow.Add(10 * time.Minute)
				if lapsed {
					exp = testNow.Add(-time.Minute)
				}
				sign := func(store.Request) (receipt.Receipt, error) {
					return receipt.Receipt{Body: receipt.Body{ExpiresAt: exp}}, nil
				}
				if _, err := r.st.Approve(ctx, id, testNow, false, sign); err != nil {
					t.Fatal(err)
				}
			}
			out := func(id, state string, seq int64, why string) {
				if _, err := r.st.ApplyOutcome(ctx, id, store.OutcomeReport{State: state, Seq: seq, Reason: why}, testNow); err != nil {
					t.Fatal(err)
				}
			}
			var items []api.BatchItem
			canChange := false
			for i, k := range c.children {
				id := "child" + string(rune('a'+i))
				items = append(items, api.BatchItem{RequestID: id, PayloadSHA256: strings.Repeat("ab", 32)})
				if k == "gone" {
					continue
				}
				mk(id, api.KindEmailSend, []byte(`{}`), k == "lapsed")
				switch k {
				case "sent", "failed", "uncertain", "would_send", "expired":
					out(id, map[string]string{"sent": store.OutcomeSent, "failed": store.OutcomeFailed, "uncertain": store.OutcomeUncertain, "would_send": store.OutcomeWouldSend, "expired": store.OutcomeExpired}[k], 1, "")
				case "sending":
					out(id, store.OutcomeExecuting, 1, "")
					canChange = true
				case "retrying":
					out(id, store.OutcomeFailed, 0, "rate_limited")
					canChange = true
				case "enable":
					out(id, store.OutcomeFailed, 0, store.ReasonWaitingForEnable)
					canChange = true
				case "waiting":
					canChange = true
				}
			}
			payload, _ := json.Marshal(api.BatchPayload{Owner: testOwner, AccountID: "acc_work", FromAddress: "alice@example.com", Items: items})
			mk("batch", api.KindEmailSendBatch, payload, c.parentLapsed)
			rec := r.do(http.MethodGet, "/approve/r/batch/state", "", nil)
			var body map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusOK {
				t.Fatalf("state %d %s", rec.Code, rec.Body)
			}
			if body["execution"] != c.want {
				t.Errorf("execution %q, want %q (%s)", body["execution"], c.want, rec.Body)
			}
			if got := body["sent"] + "," + body["dry_run"] + "," + body["not_sent"]; c.counts != "" && got != c.counts {
				t.Errorf("counts %q, want %q", got, c.counts)
			}
			// All children only gone: the parent's own state decides whether to poll.
			if c.children[0] != "gone" || len(c.children) > 1 {
				if ExecTerminal(body["execution"]) == canChange {
					t.Errorf("execution %q: terminal=%v but a child can still change=%v", body["execution"], ExecTerminal(body["execution"]), canChange)
				}
			}
		})
	}
}

// A read that fails is not an answer: the state read is an error without an
// execution, so the page keeps polling, instead of a guessed terminal value.
func TestStateBatchReadFailureIsTransient(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	sign := func(store.Request) (receipt.Receipt, error) {
		return receipt.Receipt{Body: receipt.Body{ExpiresAt: testNow.Add(-time.Minute)}}, nil
	}
	item := api.BatchItem{RequestID: "childa", PayloadSHA256: strings.Repeat("ab", 32)}
	payload, _ := json.Marshal(api.BatchPayload{Owner: testOwner, AccountID: "acc_work", FromAddress: "alice@example.com", Items: []api.BatchItem{item}})
	for id, kind := range map[string]string{"childa": api.KindEmailSend, "batch": api.KindEmailSendBatch} {
		p := []byte(`{}`)
		if kind == api.KindEmailSendBatch {
			p = payload
		}
		if _, _, err := r.st.CreateRequest(ctx, store.Request{ID: id, Owner: testOwner, Kind: kind, IdempotencyKey: id, PayloadSHA256: strings.Repeat("ab", 32),
			Payload: p, Created: testNow, Expires: testNow.Add(time.Hour)}, []byte(`{}`)); err != nil {
			t.Fatal(err)
		}
		if _, err := r.st.Approve(ctx, id, testNow, false, sign); err != nil {
			t.Fatal(err)
		}
	}
	// A store that cannot open the sealed batch content (a KMS failure).
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	seal, err := envelope.NewLocal(key)
	if err != nil {
		t.Fatal(err)
	}
	broken := &Server{Store: store.NewWithClock(r.b, seal, func() time.Time { return testNow }), Owner: testOwner, Now: func() time.Time { return testNow }}
	req := httptest.NewRequest(http.MethodGet, "/approve/r/batch/state", nil)
	rec := httptest.NewRecorder()
	broken.Handler().ServeHTTP(rec, req)
	if rec.Code == http.StatusOK || strings.Contains(rec.Body.String(), "execution") {
		t.Errorf("a failed read answered %d %s", rec.Code, rec.Body)
	}
}

// notifyLog records what the approver told moose-email, and what the store
// held at that moment.
type notifyLog struct {
	st   *store.Store
	ids  []string
	seen []string // the request's status when it was announced
}

func (n *notifyLog) Approved(ctx context.Context, ids ...string) {
	for _, id := range ids {
		req, err := n.st.GetRequest(ctx, id)
		status := "unreadable"
		if err == nil {
			status = req.Status
		}
		n.ids, n.seen = append(n.ids, id), append(n.seen, status)
	}
}

// The approval is committed before moose-email is told, so the event's reader
// always finds it approved; a deny or a request of another kind announces
// nothing.
func TestApproveCommitsBeforeInvoke(t *testing.T) {
	r := newRig(t)
	r.enroll()
	nl := &notifyLog{st: r.st}
	r.srv.Notify = nl
	ok, no := r.enableRequest("ka"), r.enableRequest("kb")
	if rec := r.decide(ok, "approve"); rec.Code != http.StatusOK {
		t.Fatalf("approve: %d %s", rec.Code, rec.Body)
	}
	if rec := r.decide(no, "deny"); rec.Code != http.StatusOK {
		t.Fatalf("deny: %d %s", rec.Code, rec.Body)
	}
	if len(nl.ids) != 1 || nl.ids[0] != ok || nl.seen[0] != store.StatusApproved {
		t.Fatalf("announced %v with statuses %v, want only %s, already approved", nl.ids, nl.seen, ok)
	}
}

// An invoke that cannot even be queued never undoes or blocks the approval.
func TestApprovalStandsWhenTheInvokeIsMissing(t *testing.T) {
	r := newRig(t)
	r.enroll()
	r.srv.Notify = nil
	id := r.enableRequest("kc")
	if rec := r.decide(id, "approve"); rec.Code != http.StatusOK {
		t.Fatalf("approve: %d %s", rec.Code, rec.Body)
	}
	if got := r.do(http.MethodGet, "/approve/r/"+id+"/state", "", nil).Body.String(); !strings.Contains(got, "approved") {
		t.Fatalf("state = %s", got)
	}
}
