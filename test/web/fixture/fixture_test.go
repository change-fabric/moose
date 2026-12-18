package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"golang.org/x/oauth2"

	"github.com/change-fabric/moose/internal/email/sendflow"
)

const testOrigin = "http://localhost:8199"

func newServer(t *testing.T, o Options) *Server {
	t.Helper()
	f := &Server{origin: testOrigin}
	if err := f.reset(o); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.stack().Close() })
	return f
}

type resp struct {
	Code    int
	Body    string
	Cookies []*http.Cookie
}

func call(t *testing.T, f *Server, method, path string, body any, cookies ...*http.Cookie) resp {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	r := httptest.NewRequest(method, testOrigin+path, rd)
	if method == http.MethodPost {
		r.Header.Set("Origin", testOrigin)
		r.Header.Set("Content-Type", "application/json")
	}
	for _, c := range cookies {
		r.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	f.Handler().ServeHTTP(rec, r)
	b, _ := io.ReadAll(rec.Result().Body)
	return resp{rec.Code, string(b), rec.Result().Cookies()}
}

func signedIn(t *testing.T, f *Server) *http.Cookie {
	t.Helper()
	r := call(t, f, http.MethodGet, "/__fixture/session", nil)
	for _, c := range r.Cookies {
		if c.Name == "moose_ws" {
			return c
		}
	}
	t.Fatalf("no workspace cookie from /__fixture/session: %d %v", r.Code, r.Cookies)
	return nil
}

func TestSmallCorpusSeedsPendingAndHistoryAndServesTheShellOnlyWhenSignedIn(t *testing.T) {
	f := newServer(t, Options{Providers: "google", Corpus: "small", Enrolled: true})
	inf := f.stack().info("test")
	if len(inf.Pending) != 10 || inf.History != 14 {
		t.Fatalf("seeded %d pending and %d history, want 10 and 14: %+v", len(inf.Pending), inf.History, inf)
	}
	if r := call(t, f, http.MethodGet, "/approve/queue", nil); r.Code != http.StatusUnauthorized || !strings.Contains(r.Body, `id="login"`) {
		t.Fatalf("signed-out queue = %d, want 401 with the passkey sign-in:\n%.300s", r.Code, r.Body)
	}
	c := signedIn(t, f)
	if r := call(t, f, http.MethodGet, "/approve/queue", nil, c); r.Code != 200 || !strings.Contains(r.Body, `<div id="root">`) {
		t.Fatalf("signed-in queue = %d, want the workspace shell:\n%.300s", r.Code, r.Body)
	}
	var q struct {
		Items []struct{ ID, State string } `json:"items"`
	}
	r := call(t, f, http.MethodGet, "/approve/queue/api/queue", nil, c)
	if err := json.Unmarshal([]byte(r.Body), &q); err != nil || len(q.Items) != len(inf.Pending) {
		t.Fatalf("queue API = %d, %v, %d items, want %d: %.200s", r.Code, err, len(q.Items), len(inf.Pending), r.Body)
	}
	var h struct {
		Items []struct{ ID, Status string } `json:"items"`
	}
	r = call(t, f, http.MethodGet, "/approve/queue/api/history", nil, c)
	if err := json.Unmarshal([]byte(r.Body), &h); err != nil || len(h.Items) != 14 {
		t.Fatalf("history API = %d, %v, %d items, want the 14 decided requests and none of the pending: %.200s", r.Code, err, len(h.Items), r.Body)
	}
	for _, it := range h.Items {
		if it.Status == "pending" {
			t.Errorf("history lists a pending request: %+v", it)
		}
	}
}

func TestProvidersDecideWhichAccountsExist(t *testing.T) {
	list := func(providers string) []string {
		f := newServer(t, Options{Providers: providers, Corpus: "empty", Enrolled: true})
		r := call(t, f, http.MethodGet, "/connect/api/accounts", nil, signedIn(t, f))
		var out struct {
			Accounts []struct{ ID, Provider string } `json:"accounts"`
			Catalog  []struct {
				ID, Availability string
			} `json:"catalog"`
		}
		if err := json.Unmarshal([]byte(r.Body), &out); err != nil {
			t.Fatalf("%v: %.200s", err, r.Body)
		}
		var ids []string
		for _, a := range out.Accounts {
			ids = append(ids, a.Provider+":"+a.ID)
		}
		for _, c := range out.Catalog {
			ids = append(ids, "catalog:"+c.ID+"="+c.Availability)
		}
		return ids
	}
	g := strings.Join(list("google"), " ")
	if strings.Contains(g, "microsoft:") || !strings.Contains(g, "catalog:microsoft=coming_soon") {
		t.Errorf("a Google-only deployment must show Microsoft as coming soon with no Microsoft accounts: %s", g)
	}
	m := strings.Join(list("google,microsoft"), " ")
	for _, want := range []string{"microsoft:acct-ms-work", "microsoft:acct-ms-personal", "catalog:microsoft=active"} {
		if !strings.Contains(m, want) {
			t.Errorf("a microsoft.enabled deployment lacks %q: %s", want, m)
		}
	}
	if !strings.Contains(m, "catalog:proton=coming_soon") || !strings.Contains(g, "catalog:proton=coming_soon") {
		t.Errorf("Proton is coming soon in both: %s | %s", g, m)
	}
}

func TestResetBuildsAFreshStackAndDropsTheOldOne(t *testing.T) {
	f := newServer(t, Options{Providers: "google", Corpus: "small", Enrolled: true})
	c := signedIn(t, f)
	first := f.stack().info("t").Pending["mail-dana-1"]
	if err := f.reset(Options{Providers: "google", Corpus: "empty", Enrolled: true}); err != nil {
		t.Fatal(err)
	}
	inf := f.stack().info("t")
	if len(inf.Pending) != 0 || inf.History != 0 {
		t.Fatalf("an empty corpus holds %d pending, %d history", len(inf.Pending), inf.History)
	}
	// The old session cookie still names the owner (same secret) but the old requests are gone.
	if r := call(t, f, http.MethodGet, "/approve/r/"+first, nil); r.Code != http.StatusNotFound {
		t.Fatalf("a request of the old stack = %d, want 404", r.Code)
	}
	if r := call(t, f, http.MethodGet, "/approve/queue/api/queue", nil, c); r.Code != http.StatusOK || strings.Contains(r.Body, first) {
		t.Fatalf("queue after reset = %d %.200s", r.Code, r.Body)
	}
	if err := f.reset(Options{Providers: "nope"}); err == nil {
		t.Fatal("an unknown provider set was accepted")
	}
	if f.stack() == nil || f.stack().opts.Corpus != "empty" {
		t.Fatal("a refused reset replaced the running stack")
	}
}

// The browser tests answer the page's WebAuthn request through this route, so
// it has to produce an assertion the real sign-in ceremony verifies.
func TestWebAuthnStandInSignsInThroughTheRealCeremony(t *testing.T) {
	f := newServer(t, Options{Providers: "google", Corpus: "empty", Enrolled: true})
	begin := call(t, f, http.MethodPost, "/approve/queue/login/begin", map[string]any{})
	if begin.Code != http.StatusOK {
		t.Fatalf("login begin = %d %s", begin.Code, begin.Body)
	}
	var opts struct {
		PublicKey struct {
			Challenge string `json:"challenge"`
		} `json:"publicKey"`
	}
	if err := json.Unmarshal([]byte(begin.Body), &opts); err != nil || opts.PublicKey.Challenge == "" {
		t.Fatalf("login options: %v %s", err, begin.Body)
	}
	signed := call(t, f, http.MethodPost, "/__fixture/webauthn", json.RawMessage(begin.Body))
	if signed.Code != http.StatusOK {
		t.Fatalf("stand-in = %d %s", signed.Code, signed.Body)
	}
	fin := call(t, f, http.MethodPost, "/approve/queue/login/finish", json.RawMessage(signed.Body))
	if fin.Code != http.StatusOK {
		t.Fatalf("login finish = %d %s", fin.Code, fin.Body)
	}
	var got bool
	for _, c := range fin.Cookies {
		got = got || (c.Name == "moose_ws" && c.Value != "")
	}
	if !got {
		t.Fatal("a verified passkey assertion did not start a workspace session")
	}
	// A challenge nobody issued is not signed into a session.
	bad := call(t, f, http.MethodPost, "/__fixture/webauthn", map[string]any{"publicKey": map[string]string{"challenge": "AAAA"}})
	if fin := call(t, f, http.MethodPost, "/approve/queue/login/finish", json.RawMessage(bad.Body)); fin.Code == http.StatusOK {
		t.Fatalf("an assertion over a challenge the server never issued was accepted: %s", fin.Body)
	}
}

func TestControlRoutesDecideAdvanceAndReportOutcomes(t *testing.T) {
	f := newServer(t, Options{Providers: "google", Corpus: "small", Enrolled: true})
	c := signedIn(t, f)
	id := f.stack().info("t").Pending["mail-dana-2"]
	if r := call(t, f, http.MethodPost, "/__fixture/decide?id="+id+"&action=approve", nil); r.Code != http.StatusNoContent {
		t.Fatalf("decide = %d %s", r.Code, r.Body)
	}
	if r := call(t, f, http.MethodPost, "/__fixture/decide?id="+id+"&action=deny", nil); r.Code != http.StatusConflict {
		t.Fatalf("deciding twice = %d, want 409", r.Code)
	}
	if r := call(t, f, http.MethodPost, "/__fixture/outcome?id="+id+"&state=sent", nil); r.Code != http.StatusNoContent {
		t.Fatalf("outcome = %d %s", r.Code, r.Body)
	}
	r := call(t, f, http.MethodGet, "/approve/queue/api/history", nil, c)
	if !strings.Contains(r.Body, `"outcome":"sent"`) || !strings.Contains(r.Body, id) {
		t.Fatalf("history does not show the sent outcome of %s: %.300s", id, r.Body)
	}
	other := f.stack().info("t").Pending["mail-studio-2"]
	call(t, f, http.MethodPost, "/__fixture/advance?seconds=960", nil)
	if r := call(t, f, http.MethodGet, "/approve/queue/api/queue", nil, c); strings.Contains(r.Body, other) {
		t.Fatalf("a request past its 15 minutes is still offered: %.200s", r.Body)
	}
}

func TestBatchRouteRequestsOneBatchOfFreshMessages(t *testing.T) {
	f := newServer(t, Options{Providers: "google", Corpus: "small", Enrolled: true})
	c := signedIn(t, f)
	r := call(t, f, http.MethodPost, "/__fixture/batch", map[string]any{"key": "b", "subjects": []string{"One", "Two"}})
	var out struct {
		ID    string   `json:"id"`
		Items []string `json:"items"`
	}
	if r.Code != http.StatusOK || json.Unmarshal([]byte(r.Body), &out) != nil || out.ID == "" || len(out.Items) != 2 {
		t.Fatalf("batch = %d %s", r.Code, r.Body)
	}
	q := call(t, f, http.MethodGet, "/approve/queue/api/queue", nil, c)
	if !strings.Contains(q.Body, `"kind":"email-send-batch"`) || strings.Count(q.Body, `"batch_child_of":"`+out.ID+`"`) != 2 {
		t.Fatalf("the queue does not hold the batch and its two messages: %.400s", q.Body)
	}
	if r := call(t, f, http.MethodPost, "/__fixture/batch", map[string]any{"key": "b"}); r.Code != http.StatusBadRequest {
		t.Fatalf("a batch without subjects = %d, want 400", r.Code)
	}
}

func TestLargeCorpusHolds600DecidedRequestsSpreadOverTime(t *testing.T) {
	if testing.Short() {
		t.Skip("seeds 600 passkey ceremonies")
	}
	f := newServer(t, Options{Providers: "google,microsoft", Corpus: "large", Enrolled: true})
	if n := f.stack().info("t").History; n != 600 {
		t.Fatalf("history = %d, want 600", n)
	}
	c := signedIn(t, f)
	seen, cursor := 0, ""
	for {
		r := call(t, f, http.MethodGet, "/approve/queue/api/history?cursor="+cursor, nil, c)
		var p struct {
			Items []struct {
				Created string `json:"created"`
			} `json:"items"`
			Next string `json:"next_cursor"`
		}
		if err := json.Unmarshal([]byte(r.Body), &p); err != nil {
			t.Fatal(err)
		}
		seen += len(p.Items)
		if p.Next == "" {
			break
		}
		cursor = p.Next
	}
	if seen != 600 {
		t.Fatalf("paged %d history items, want 600", seen)
	}
}

func TestTheFixtureRefusesANonLocalOrigin(t *testing.T) {
	for _, o := range []string{"http://localhost:8101", "http://127.0.0.1:8101", "http://[::1]:8101", "https://moose.sandbox.test", "http://app.localhost:9000"} {
		if err := checkOrigin(o); err != nil {
			t.Errorf("checkOrigin(%q) = %v, want nil", o, err)
		}
	}
	for _, o := range []string{"https://moose.changefabric.org", "https://localhost.changefabric.org", "http://10.0.0.5:8101", "https://test.example.com", "http://evil.test.example"} {
		if checkOrigin(o) == nil {
			t.Errorf("checkOrigin(%q) = nil, want a refusal", o)
		}
	}
}

func TestTheFakeProviderRejectsAVerifierThatDoesNotMatchTheChallenge(t *testing.T) {
	mux := http.NewServeMux()
	(&fakeProvider{}).routes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	verifier := oauth2.GenerateVerifier()
	q := url.Values{"redirect_uri": {"http://localhost/cb"}, "state": {"s"},
		"code_challenge": {oauth2.S256ChallengeFromVerifier(verifier)}, "code_challenge_method": {"S256"}}
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := c.Get(srv.URL + "/__fixture/oauth/google/authorize?" + q.Encode())
	if err != nil {
		t.Fatal(err)
	}
	loc, _ := url.Parse(res.Header.Get("Location"))
	code := loc.Query().Get("code")
	for _, tc := range []struct {
		verifier string
		want     int
	}{{oauth2.GenerateVerifier(), http.StatusBadRequest}, {"", http.StatusBadRequest}, {verifier, http.StatusOK}} {
		res, err := http.PostForm(srv.URL+"/__fixture/oauth/google/token", url.Values{"code": {code}, "code_verifier": {tc.verifier}})
		if err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != tc.want {
			t.Errorf("token with verifier %q = %d, want %d", tc.verifier, res.StatusCode, tc.want)
		}
	}
}

// An approved mail goes through the real send engine to the account's fake
// mailbox: requested, approved with a signed receipt, dispatched by the status
// call, and listed as sent with its recipients and subject.
func TestAnApprovedMailIsDeliveredToTheFakeMailbox(t *testing.T) {
	f := newServer(t, Options{Providers: "google", Corpus: "empty", Enrolled: true})
	id := mailAndApprove(t, f, mailIn{Account: "acct-sending", To: []string{"lee@elsewhere.example"}, Subject: "Fixture send", Body: "Hello."})
	if r := call(t, f, http.MethodPost, "/__fixture/send-status?id="+id, nil); r.Code != http.StatusOK || !strings.Contains(r.Body, `"sent"`) {
		t.Fatalf("send-status = %d %s", r.Code, r.Body)
	}
	var sent []sentMail
	_ = json.Unmarshal([]byte(call(t, f, http.MethodGet, "/__fixture/sent", nil).Body), &sent)
	want := []sentMail{{AccountID: "acct-sending", From: "dana@gmail.example", To: []string{"lee@elsewhere.example"}, Subject: "Fixture send"}}
	if len(sent) != 1 || sent[0].AccountID != want[0].AccountID || sent[0].Subject != want[0].Subject || strings.Join(sent[0].To, ",") != "lee@elsewhere.example" || !strings.Contains(sent[0].From, "dana@gmail.example") {
		t.Fatalf("sent = %+v, want %+v", sent, want)
	}
}

// mailAndApprove requests a send through /__fixture/mail, checks nothing is
// delivered yet, and approves it. It returns the request id.
func mailAndApprove(t *testing.T, f *Server, in mailIn) string {
	t.Helper()
	r := call(t, f, http.MethodPost, "/__fixture/mail", in)
	if r.Code != http.StatusOK {
		t.Fatalf("mail = %d %s", r.Code, r.Body)
	}
	var out sendflow.RequestOut
	if err := json.Unmarshal([]byte(r.Body), &out); err != nil || len(out.Items) != 1 {
		t.Fatalf("mail answered %s", r.Body)
	}
	id := out.Items[0].RequestID
	if got := call(t, f, http.MethodGet, "/__fixture/sent", nil).Body; strings.TrimSpace(got) != "[]" {
		t.Fatalf("sent before approval: %s", got)
	}
	if r := call(t, f, http.MethodPost, "/__fixture/decide?id="+id+"&action=approve", nil); r.Code != http.StatusNoContent {
		t.Fatalf("decide = %d %s", r.Code, r.Body)
	}
	return id
}

func TestSMTPIMAPStackHasARealMailServerAndOnlyReachesIt(t *testing.T) {
	f := newServer(t, Options{Providers: "google,smtpimap", Corpus: "empty", Enrolled: true})
	c := signedIn(t, f)
	inf := f.stack().info("t")
	if inf.SMTPIMAP == nil || inf.SMTPIMAP.SMTPPort == 0 || inf.SMTPIMAP.IMAPPort == 0 || inf.Accounts["acct-smtpimap"] != "alice@qa.test" {
		t.Fatalf("info = %+v", inf)
	}
	list := call(t, f, http.MethodGet, "/connect/api/accounts", nil, c)
	if !strings.Contains(list.Body, `"id":"acct-smtpimap"`) || !strings.Contains(list.Body, `"id":"smtpimap","label":"Other mail (SMTP and IMAP)","availability":"active"`) {
		t.Fatalf("accounts = %.600s", list.Body)
	}
	// Other stacks have no smtpimap row and no mail server.
	g := newServer(t, Options{Providers: "google", Corpus: "empty", Enrolled: true})
	if gl := call(t, g, http.MethodGet, "/connect/api/accounts", nil, signedIn(t, g)); strings.Contains(gl.Body, "smtpimap") {
		t.Errorf("a Google-only stack lists smtpimap: %.300s", gl.Body)
	}
	if r := call(t, g, http.MethodGet, "/__fixture/inbox?address=bob@qa.test", nil); r.Code != http.StatusNotFound {
		t.Errorf("inbox on a Google-only stack = %d, want 404", r.Code)
	}
}

func TestProtonStackIsAnActiveRowInFrontOfAFakeBridge(t *testing.T) {
	f := newServer(t, Options{Providers: "google,proton", Corpus: "empty", Enrolled: true})
	inf := f.stack().info("t")
	if inf.Proton == nil || len(inf.Proton.Fingerprint) != 64 || inf.Proton.Users["alice@qa.test"] == "" || inf.SMTPIMAP != nil {
		t.Fatalf("info = %+v", inf)
	}
	list := call(t, f, http.MethodGet, "/connect/api/accounts", nil, signedIn(t, f))
	if !strings.Contains(list.Body, `"id":"proton","label":"Proton Mail","availability":"active"`) || !strings.Contains(list.Body, `"connect":"credentials_pinned"`) {
		t.Fatalf("accounts = %.800s", list.Body)
	}
	g := newServer(t, Options{Providers: "google", Corpus: "empty", Enrolled: true})
	if g.stack().info("t").Proton != nil {
		t.Error("a Google-only stack runs a fake Bridge")
	}
}

// A mail sent from the smtpimap account goes through the real send engine, an
// approval and a real SMTP submission, and lands in the recipient's inbox.
func TestSMTPIMAPSendReachesTheRecipientsMailbox(t *testing.T) {
	f := newServer(t, Options{Providers: "google,smtpimap", Corpus: "empty", Enrolled: true})
	signedIn(t, f)
	r := call(t, f, http.MethodPost, "/__fixture/mail", map[string]any{
		"account": "acct-smtpimap", "to": []string{"bob@qa.test"}, "subject": "Hello over SMTP", "body": "From the fixture."})
	if r.Code != http.StatusOK {
		t.Fatalf("mail = %d %s", r.Code, r.Body)
	}
	var out struct {
		Items []struct {
			RequestID string `json:"request_id"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(r.Body), &out); err != nil || len(out.Items) != 1 {
		t.Fatalf("mail answer = %s (%v)", r.Body, err)
	}
	id := out.Items[0].RequestID
	if got := call(t, f, http.MethodGet, "/__fixture/inbox?address=bob@qa.test&subject=Hello", nil); got.Body != "[]\n" {
		t.Fatalf("bob's inbox before the approval = %q", got.Body)
	}
	if d := call(t, f, http.MethodPost, "/__fixture/decide?id="+id+"&action=approve", nil); d.Code != http.StatusNoContent {
		t.Fatalf("decide = %d %s", d.Code, d.Body)
	}
	if st := call(t, f, http.MethodPost, "/__fixture/send-status?id="+id, nil); !strings.Contains(st.Body, `"status":"sent"`) {
		t.Fatalf("send-status = %d %s", st.Code, st.Body)
	}
	got := call(t, f, http.MethodGet, "/__fixture/inbox?address=bob@qa.test&subject=Hello", nil)
	if !strings.Contains(got.Body, `"subject":"Hello over SMTP"`) || !strings.Contains(got.Body, `"from":"alice@qa.test"`) {
		t.Fatalf("bob's inbox after the send = %s", got.Body)
	}
	if call(t, f, http.MethodGet, "/__fixture/inbox?address=nobody@qa.test", nil).Code != http.StatusNotFound {
		t.Error("an unknown mailbox was searched")
	}
}

func TestAttachmentLinkDownloadsThenExpires(t *testing.T) {
	f := newServer(t, Options{Providers: "google", Corpus: "small", Enrolled: true})
	r := call(t, f, http.MethodPost, "/__fixture/attachment", map[string]string{"part_id": "1.2", "filename": "q3 report.txt", "mime": "text/plain", "content": "Q3 revenue 42"})
	if r.Code != http.StatusOK {
		t.Fatalf("fetch: %d %s", r.Code, r.Body)
	}
	var got struct{ URL, Status, Text string }
	if err := json.Unmarshal([]byte(r.Body), &got); err != nil || got.Status != "extracted" || !strings.Contains(got.Text, "Q3 revenue") {
		t.Fatalf("result %+v err %v", got, err)
	}
	path := strings.TrimPrefix(got.URL, testOrigin)
	dl := call(t, f, http.MethodGet, path, nil)
	if dl.Code != http.StatusOK || dl.Body != "Q3 revenue 42" {
		t.Fatalf("download: %d %q", dl.Code, dl.Body)
	}
	if r := call(t, f, http.MethodPost, "/__fixture/advance?seconds=901", nil); r.Code != http.StatusOK {
		t.Fatal(r.Body)
	}
	if dl := call(t, f, http.MethodGet, path, nil); dl.Code != http.StatusForbidden || !strings.Contains(dl.Body, "expired") {
		t.Fatalf("expired link: %d %q", dl.Code, dl.Body)
	}
	if r := call(t, f, http.MethodPost, "/__fixture/attachment", map[string]string{"filename": "x"}); r.Code != http.StatusBadRequest {
		t.Fatalf("missing part id: %d", r.Code)
	}
}

// The browser tests need the providers where real ones are: on another origin,
// one each, allowed by the accounts page's form-action and not by the approvals
// page's.
func TestProviderListenGivesEachProviderAnOriginOnlyAccountsAllows(t *testing.T) {
	f := &Server{origin: testOrigin}
	srv, err := f.serveProviders("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	if err := f.reset(Options{Providers: "google,microsoft", Corpus: "small", Enrolled: true}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.stack().Close() })
	_, port, _ := strings.Cut(strings.TrimPrefix(srv.URL, "https://"), ":")
	for _, tc := range []struct{ path, want string }{
		{"/connect/google", "form-action 'self' https://localhost:" + port + " https://127.0.0.1:" + port},
		{"/approve/queue", "form-action 'self'"},
	} {
		r := httptest.NewRequest(http.MethodGet, testOrigin+tc.path, nil)
		r.AddCookie(signedIn(t, f))
		rec := httptest.NewRecorder()
		f.Handler().ServeHTTP(rec, r)
		var got string
		for _, d := range strings.Split(rec.Header().Get("Content-Security-Policy"), ";") {
			if d = strings.TrimSpace(d); strings.HasPrefix(d, "form-action") {
				got = strings.ReplaceAll(d, " https://login.live.com", "")
			}
		}
		if got != tc.want {
			t.Errorf("%s: %q, want %q", tc.path, got, tc.want)
		}
	}
	res, err := srv.Client().Get(srv.URL + "/connect/google")
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Errorf("the provider origin serves moose pages: %d", res.StatusCode)
	}
}
