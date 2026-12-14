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
	"github.com/go-webauthn/webauthn/protocol"
	"github.com/change-fabric/moose/internal/workspace/session"
)

const (
	testRPID   = "moose.example.org"
	testOrigin = "https://moose.example.org"
	testOwner  = "pat"
)

var testNow = time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)

type rig struct {
	t       *testing.T
	st      *store.Store
	handler http.Handler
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
	mux.Handle("/approve/", (&Server{
		Store: st, WebAuthn: wa, Signer: signer, RPID: testRPID, Origin: testOrigin, Owner: testOwner,
		Guard: guard, Now: clock,
	}).Handler())
	return &rig{t: t, st: st, handler: mux, auth: webauthntest.New(testRPID, testOrigin), client: &api.Client{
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

// A batch's outcomes are reported against each child, so the parent's
// execution is the aggregate of its kept children.
func TestStateAggregatesBatchChildOutcomes(t *testing.T) {
	for _, c := range []struct {
		name     string
		children []string // outcome of each kept child; "" is none yet
		want     string
	}{
		{"all sent", []string{store.OutcomeSent, store.OutcomeSent}, ExecSent},
		{"one uncertain wins", []string{store.OutcomeSent, store.OutcomeUncertain, store.OutcomeFailed}, ExecUncertain},
		{"one still executing", []string{store.OutcomeSent, store.OutcomeExecuting}, ExecSending},
		{"one not started", []string{store.OutcomeSent, ""}, ExecSending},
		{"none started", []string{"", ""}, ExecWaitingForAgent},
		{"dry run batch", []string{store.OutcomeWouldSend, store.OutcomeWouldSend}, ExecWouldSend},
		{"every child expired", []string{"expiredchild", "expiredchild"}, ExecExpired},
		{"expired and sent is a partial failure", []string{store.OutcomeSent, "expiredchild"}, ExecFailed},
		{"failed and sent", []string{store.OutcomeSent, store.OutcomeFailed}, ExecFailed},
		{"pending beats failed", []string{store.OutcomeFailed, store.OutcomeExecuting}, ExecSending},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			ctx := context.Background()
			sign := func(store.Request) (receipt.Receipt, error) {
				return receipt.Receipt{Body: receipt.Body{ExpiresAt: testNow.Add(10 * time.Minute)}}, nil
			}
			mk := func(id, kind string, payload []byte) {
				_, _, err := r.st.CreateRequest(ctx, store.Request{ID: id, Owner: testOwner, Kind: kind, IdempotencyKey: id, PayloadSHA256: strings.Repeat("ab", 32),
					Payload: payload, Created: testNow, Expires: testNow.Add(time.Hour)}, []byte(`{}`))
				if err != nil {
					t.Fatal(err)
				}
				if _, err := r.st.Approve(ctx, id, testNow, false, sign); err != nil {
					t.Fatal(err)
				}
			}
			var items []api.BatchItem
			for i, o := range c.children {
				id := "child" + string(rune('a'+i))
				mk(id, api.KindEmailSend, []byte(`{}`))
				items = append(items, api.BatchItem{RequestID: id, PayloadSHA256: strings.Repeat("ab", 32)})
				if o == "expiredchild" {
					if _, err := r.st.ApplyOutcome(ctx, id, store.OutcomeReport{State: store.OutcomeExpired, Seq: 0, Reason: "receipt_lapsed"}, testNow); err != nil {
						t.Fatal(err)
					}
				} else if o != "" {
					if _, err := r.st.ApplyOutcome(ctx, id, store.OutcomeReport{State: o, Seq: 1}, testNow); err != nil {
						t.Fatal(err)
					}
				}
			}
			payload, _ := json.Marshal(api.BatchPayload{Owner: testOwner, AccountID: "acc_work", FromAddress: "alice@example.com", Items: items})
			mk("batch", api.KindEmailSendBatch, payload)
			got := r.do(http.MethodGet, "/approve/r/batch/state", "", nil).Body.String()
			if want := `"execution":"` + c.want + `"`; !strings.Contains(got, want) {
				t.Errorf("state %s, want %s", got, want)
			}
		})
	}
}
