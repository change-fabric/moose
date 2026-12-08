package approver_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-webauthn/webauthn/protocol"

	estore "github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/approver/api"
	"github.com/change-fabric/moose/internal/approver/receipt"
	"github.com/change-fabric/moose/internal/approver/store"
	"github.com/change-fabric/moose/internal/workspace/session"
)

const qapi = "/approve/queue/api/"

// apiSess is a signed-in browser of the workspace: the shared session cookie
// plus the header CSRF token the queue API handed out.
type apiSess struct {
	h     *harness
	ws    *http.Cookie
	csrf  string
	token string
}

func (h *harness) apiLogin() *apiSess {
	h.t.Helper()
	h.enroll()
	s := &apiSess{h: h, ws: h.queueLogin()}
	r := s.do(http.MethodGet, qapi+"queue", nil, map[string]string{})
	if r.Code != http.StatusOK {
		h.t.Fatalf("queue api: %d %s", r.Code, r.Body)
	}
	for _, c := range r.Cookies {
		if c.Name == session.CSRFCookieName {
			s.csrf = c.Value
			if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode || c.Path != "/approve/queue/" {
				h.t.Fatalf("csrf cookie flags: %+v", c)
			}
		}
	}
	var out struct {
		CSRF string `json:"csrf"`
	}
	_ = json.Unmarshal([]byte(r.Body), &out)
	if s.csrf == "" || out.CSRF != s.csrf {
		h.t.Fatalf("csrf token in body %q does not match the cookie %q", out.CSRF, s.csrf)
	}
	s.token = s.csrf
	return s
}

func (s *apiSess) do(method, path string, body []byte, hdr map[string]string) resp {
	s.h.t.Helper()
	cookie := s.ws.Name + "=" + s.ws.Value
	if s.csrf != "" {
		cookie += "; " + session.CSRFCookieName + "=" + s.csrf
	}
	all := map[string]string{"Cookie": cookie, "Sec-Fetch-Site": "same-origin"}
	if s.token != "" {
		all["X-CSRF-Token"] = s.token
	}
	for k, v := range hdr {
		all[k] = v
	}
	return s.h.do(method, path, body, all)
}

func (s *apiSess) get(path string) resp { return s.do(http.MethodGet, path, nil, nil) }

func (s *apiSess) post(path string, v any) resp {
	b, _ := json.Marshal(v)
	return s.do(http.MethodPost, path, b, nil)
}

// queueItems is what the workspace rendered.
func (s *apiSess) queueItems() map[string]map[string]any {
	s.h.t.Helper()
	r := s.get(qapi + "queue")
	if r.Code != http.StatusOK {
		s.h.t.Fatalf("queue: %d %s", r.Code, r.Body)
	}
	var out struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal([]byte(r.Body), &out); err != nil {
		s.h.t.Fatal(err)
	}
	m := map[string]map[string]any{}
	for _, it := range out.Items {
		m[it["id"].(string)] = it
	}
	return m
}

// rendered is the items a client echoes: id and payload_sha256 from the views
// the queue API sent.
func (s *apiSess) rendered(ids ...string) []map[string]string {
	s.h.t.Helper()
	q := s.queueItems()
	var out []map[string]string
	for _, id := range ids {
		it, ok := q[id]
		if !ok {
			s.h.t.Fatalf("%s is not in the queue", id)
		}
		out = append(out, map[string]string{"id": id, "payload_sha256": it["payload_sha256"].(string)})
	}
	return out
}

// accountsOf are the sender accounts of ids, as a client collects them from
// the views.
func (s *apiSess) accountsOf(ids ...string) []string {
	s.h.t.Helper()
	q := s.queueItems()
	seen := map[string]bool{}
	var out []string
	for _, id := range ids {
		from, _ := q[id]["from"].(map[string]any)
		if from == nil {
			continue
		}
		a := from["account_id"].(string)
		if !seen[a] {
			seen[a] = true
			out = append(out, a)
		}
	}
	return out
}

func (s *apiSess) bulkBegin(ids []string, acks ...string) resp {
	s.h.t.Helper()
	return s.post(qapi+"bulk/begin", map[string]any{"items": s.rendered(ids...), "confirm_from": s.accountsOf(ids...), "acks": acks})
}

// bulkAssertion runs begin and answers it with the authenticator.
func (s *apiSess) bulkAssertion(ids []string, acks ...string) (assertion []byte, begin resp) {
	s.h.t.Helper()
	begin = s.bulkBegin(ids, acks...)
	if begin.Code != http.StatusOK {
		return nil, begin
	}
	var out struct {
		Assertion protocol.CredentialAssertion `json:"assertion"`
	}
	if err := json.Unmarshal([]byte(begin.Body), &out); err != nil {
		s.h.t.Fatal(err)
	}
	return s.h.auth.Assert(&out.Assertion), begin
}

func (s *apiSess) bulkApprove(ids []string, acks ...string) resp {
	s.h.t.Helper()
	a, begin := s.bulkAssertion(ids, acks...)
	if a == nil {
		return begin
	}
	return s.do(http.MethodPost, qapi+"bulk/finish", a, nil)
}

func errCode(t *testing.T, r resp) string {
	t.Helper()
	var e struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal([]byte(r.Body), &e)
	return e.Error
}

func (h *harness) status(id string) string {
	h.t.Helper()
	r, err := h.st.GetRequest(context.Background(), id)
	if err != nil {
		h.t.Fatal(err)
	}
	return r.Status
}

// tamper rewrites a stored request row, as another writer would.
func (h *harness) tamper(id string, fn func(*store.Request)) {
	h.t.Helper()
	it, ok, err := h.b.Get(context.Background(), "REQ#"+id, "META")
	if err != nil || !ok {
		h.t.Fatalf("get %s: %v %v", id, ok, err)
	}
	var r store.Request
	if err := json.Unmarshal(it.Data, &r); err != nil {
		h.t.Fatal(err)
	}
	fn(&r)
	it.Data, _ = json.Marshal(r)
	ver := it.Ver
	it.Ver++
	if err := h.b.Transact(context.Background(), []estore.Op{{Kind: estore.OpPut, Item: it, Cond: estore.Cond{Kind: estore.CondVer, Ver: ver}}}); err != nil {
		h.t.Fatal(err)
	}
}

func ids(rs ...api.CreateResponse) []string {
	var out []string
	for _, r := range rs {
		out = append(out, r.RequestID)
	}
	return out
}

func (h *harness) sends(a acct, n int, prefix string) []api.CreateResponse {
	var out []api.CreateResponse
	for i := 0; i < n; i++ {
		d := fmt.Sprintf("%s-%d", prefix, i)
		out = append(out, h.create(sendBody(a, sendOpts{Draft: d, To: []string{d + "@elsewhere.example"}})))
	}
	return out
}

func TestQueueAPIRequiresSessionAndCSRF(t *testing.T) {
	h := newHarness(t)
	s := h.apiLogin()
	for _, p := range []string{"queue", "version", "history"} {
		if r := h.get(qapi + p); r.Code != http.StatusUnauthorized || errCode(t, r) != "signed_out" {
			t.Errorf("GET %s with no session = %d %s", p, r.Code, r.Body)
		}
	}
	// A signed-in POST without the header token, with a wrong one, from
	// another origin, or cross-site is refused.
	body := []byte(`{"items":[]}`)
	for name, hdr := range map[string]map[string]string{
		"no token":          {"X-CSRF-Token": ""},
		"bad token":         {"X-CSRF-Token": "nope"},
		"cross-site":        {"Sec-Fetch-Site": "cross-site"},
		"same-site":         {"Sec-Fetch-Site": "same-site"},
		"no fetch metadata": {"Sec-Fetch-Site": ""},
		"no origin":         {"Origin": ""},
		"bad origin":        {"Origin": "https://evil.example"},
	} {
		if r := s.do(http.MethodPost, qapi+"bulk/begin", body, hdr); r.Code != http.StatusForbidden || errCode(t, r) != "csrf" {
			t.Errorf("%s: %d %s, want 403 csrf", name, r.Code, r.Body)
		}
	}
	// Sign out clears the CSRF cookie and the session stops working.
	if r := s.do(http.MethodPost, "/approve/queue/signout", nil, nil); r.Code != http.StatusOK {
		t.Fatalf("sign out: %d %s", r.Code, r.Body)
	}
	if r := s.get(qapi + "version"); r.Code != http.StatusUnauthorized {
		t.Errorf("version after sign out = %d", r.Code)
	}
}

func TestQueueAPIExcludesDashboardSession(t *testing.T) {
	h := newHarness(t)
	s := h.apiLogin()
	mail := h.create(sendBody(work, sendOpts{}))
	dash, _ := json.Marshal(api.DashboardSessionPayload{Owner: owner, ClientID: "c1", ClientName: "Claude", RedirectURIHost: "claude.ai", TxnHash: sum("q")})
	ds := h.create(api.CreateBody{IdempotencyKey: "dash-q", Kind: api.KindDashboardSession, Payload: dash})

	q := s.queueItems()
	if _, ok := q[ds.RequestID]; ok {
		t.Fatal("a dashboard sign-in is listed in the workspace queue")
	}
	it, ok := q[mail.RequestID]
	if !ok || it["workspace"] != true || it["state"] != "pending" {
		t.Fatalf("the email is missing or wrong: %v", it)
	}
	// It cannot be put in a bulk either, and is not in history.
	if r := s.post(qapi+"bulk/begin", map[string]any{"items": []map[string]string{{"id": ds.RequestID, "payload_sha256": ds.PayloadSHA256}}}); r.Code != http.StatusConflict || errCode(t, r) != "not_bulk" {
		t.Errorf("bulk of a dashboard sign-in = %d %s", r.Code, r.Body)
	}
	if r := h.decide(mail.RequestID, "deny"); r.Code != http.StatusOK {
		t.Fatalf("deny: %d %s", r.Code, r.Body)
	}
	hist := s.get(qapi + "history")
	if strings.Contains(hist.Body, ds.RequestID) || !strings.Contains(hist.Body, mail.RequestID) {
		t.Errorf("history should list the email and not the sign-in: %s", hist.Body)
	}
	if r := s.get(qapi + "history/" + ds.RequestID); r.Code != http.StatusNotFound {
		t.Errorf("history of a sign-in = %d", r.Code)
	}
}

// reads counts the approver store's backend calls.
type countingBackend struct {
	estore.Backend
	gets, queries atomic.Int32
}

func (c *countingBackend) Get(ctx context.Context, pk, sk string) (estore.Item, bool, error) {
	c.gets.Add(1)
	return c.Backend.Get(ctx, pk, sk)
}
func (c *countingBackend) Query(ctx context.Context, pk, p string) ([]estore.Item, error) {
	c.queries.Add(1)
	return c.Backend.Query(ctx, pk, p)
}
func (c *countingBackend) QueryIndex(ctx context.Context, g string) ([]estore.Item, error) {
	c.queries.Add(1)
	return c.Backend.QueryIndex(ctx, g)
}

func TestVersionEndpointSingleRead(t *testing.T) {
	cb := &countingBackend{}
	h := newHarnessOn(t, func(b estore.Backend) estore.Backend { cb.Backend = b; return cb })
	s := h.apiLogin()
	h.create(sendBody(work, sendOpts{}))
	cb.gets.Store(0)
	cb.queries.Store(0)
	r := s.get(qapi + "version")
	if r.Code != http.StatusOK {
		t.Fatalf("version = %d %s", r.Code, r.Body)
	}
	if g, q := cb.gets.Load(), cb.queries.Load(); g != 1 || q != 0 {
		t.Fatalf("version made %d gets and %d queries, want exactly one get (VER#owner) and no query", g, q)
	}
	var v struct {
		Version int64 `json:"version"`
	}
	_ = json.Unmarshal([]byte(r.Body), &v)
	want, _ := h.st.Version(context.Background(), owner)
	if v.Version != want || want == 0 {
		t.Errorf("version = %d, want %d (non-zero after a create)", v.Version, want)
	}
	h.create(sendBody(work, sendOpts{Draft: "second"}))
	var v2 struct {
		Version int64 `json:"version"`
	}
	_ = json.Unmarshal([]byte(s.get(qapi+"version").Body), &v2)
	if v2.Version <= v.Version {
		t.Errorf("version did not rise on a create: %d -> %d", v.Version, v2.Version)
	}
}

func TestHistoryPaginationCoversCorpus(t *testing.T) {
	h := newHarness(t)
	s := h.apiLogin()
	const n = 120
	want := map[string]bool{}
	for i := 0; i < n; i++ {
		c := h.create(sendBody(work, sendOpts{Draft: fmt.Sprintf("h%03d", i)}))
		if r := h.decide(c.RequestID, "deny"); r.Code != http.StatusOK {
			t.Fatalf("deny %d: %d %s", i, r.Code, r.Body)
		}
		want[c.RequestID] = true
		h.advance(time.Second)
	}
	got := map[string]bool{}
	cursor, pages := "", 0
	for {
		r := s.get(qapi + "history?cursor=" + cursor)
		if r.Code != http.StatusOK {
			t.Fatalf("history page %d = %d %s", pages, r.Code, r.Body)
		}
		var out struct {
			Items []struct {
				ID               string `json:"id"`
				ContentAvailable bool   `json:"content_available"`
				View             *struct {
					Mail *struct{ Subject string } `json:"mail"`
				} `json:"view"`
			} `json:"items"`
			Next string `json:"next_cursor"`
		}
		if err := json.Unmarshal([]byte(r.Body), &out); err != nil {
			t.Fatal(err)
		}
		if len(out.Items) > 50 {
			t.Fatalf("page %d has %d items, want at most 50", pages, len(out.Items))
		}
		for _, it := range out.Items {
			if got[it.ID] {
				t.Fatalf("%s appears on two pages", it.ID)
			}
			got[it.ID] = true
			if !it.ContentAvailable || it.View == nil || it.View.Mail == nil || it.View.Mail.Subject != "Friday" {
				t.Fatalf("history item %s has no decrypted content: %+v", it.ID, it)
			}
		}
		pages++
		if out.Next == "" {
			break
		}
		cursor = out.Next
	}
	if len(got) != n || pages != 3 {
		t.Fatalf("paged %d requests in %d pages, want %d in 3", len(got), pages, n)
	}
	for id := range want {
		if !got[id] {
			t.Errorf("%s never appeared in history", id)
		}
	}

	// Past content_days the metadata stays and the body is marked unavailable.
	h.advance(store.DefaultContentRetention + 24*time.Hour)
	s2 := &apiSess{h: h, ws: h.queueLogin(), csrf: s.csrf, token: s.token}
	r := s2.get(qapi + "history")
	var old struct {
		Items []struct {
			ID               string          `json:"id"`
			ContentAvailable bool            `json:"content_available"`
			View             json.RawMessage `json:"view"`
		} `json:"items"`
	}
	_ = json.Unmarshal([]byte(r.Body), &old)
	if len(old.Items) == 0 || old.Items[0].ContentAvailable || len(old.Items[0].View) != 0 {
		t.Fatalf("content past content_days still served: %s", r.Body)
	}
	// And a single entry reads the same way.
	one := s2.get(qapi + "history/" + old.Items[0].ID)
	if one.Code != http.StatusOK || strings.Contains(one.Body, "Friday") {
		t.Errorf("history/{id} past retention = %d %s", one.Code, one.Body)
	}
	if r := s2.get(qapi + "history/apr_missing"); r.Code != http.StatusNotFound {
		t.Errorf("unknown history id = %d", r.Code)
	}
}

// A request still waiting for the owner is in Pending, not in History: the
// History tab lists what was decided or lapsed, and a pending request is not
// served by history/{id} either.
func TestHistoryHoldsOnlyDecidedRequests(t *testing.T) {
	h := newHarness(t)
	s := h.apiLogin()
	waiting := h.create(sendBody(work, sendOpts{Draft: "waiting"})).RequestID
	denied := h.create(sendBody(work, sendOpts{Draft: "denied"})).RequestID
	lapsing := h.create(sendBody(work, sendOpts{Draft: "lapsing"})).RequestID
	if r := h.decide(denied, "deny"); r.Code != http.StatusOK {
		t.Fatalf("deny: %d %s", r.Code, r.Body)
	}
	statuses := func() map[string]string {
		var out struct {
			Items []struct {
				ID     string `json:"id"`
				Status string `json:"status"`
			} `json:"items"`
		}
		r := s.get(qapi + "history")
		if err := json.Unmarshal([]byte(r.Body), &out); err != nil {
			t.Fatalf("%v: %s", err, r.Body)
		}
		m := map[string]string{}
		for _, it := range out.Items {
			m[it.ID] = it.Status
		}
		return m
	}
	got := statuses()
	if _, ok := got[waiting]; ok || got[lapsing] != "" || got[denied] != "denied" {
		t.Fatalf("history holds %v, want only the denied request %s", got, denied)
	}
	if r := s.get(qapi + "history/" + waiting); r.Code != http.StatusNotFound {
		t.Errorf("history/{id} of a pending request = %d, want 404", r.Code)
	}
	// Once it lapses unsent it is history: the owner never decided it.
	h.advance(store.RequestLifetime + time.Minute)
	got = statuses()
	if got[waiting] != "expired" || got[lapsing] != "expired" {
		t.Errorf("after the lifetime the lapsed requests should be in history as expired: %v", got)
	}
}

func TestHistoryItemReturnsDecryptedContent(t *testing.T) {
	h := newHarness(t)
	s := h.apiLogin()
	c := h.create(sendBody(work, sendOpts{Body: "Secret plan.\n"}))
	h.approveSend(c.RequestID)
	r := s.get(qapi + "history/" + c.RequestID)
	if r.Code != http.StatusOK || !strings.Contains(r.Body, "Secret plan.") || !strings.Contains(r.Body, `"status":"approved"`) {
		t.Fatalf("history item = %d %s", r.Code, r.Body)
	}
	// The queue no longer lists it.
	if _, ok := s.queueItems()[c.RequestID]; ok {
		t.Error("a decided request is still in the queue")
	}
}

func TestBulkApprovesEverySelectedRequestWithOneAssertion(t *testing.T) {
	h := newHarness(t)
	s := h.apiLogin()
	a := h.sends(work, 3, "w")
	b := h.sends(personal, 2, "p")
	all := ids(append(a, b...)...)

	begin := s.bulkBegin(all)
	if begin.Code != http.StatusOK {
		t.Fatalf("bulk begin = %d %s", begin.Code, begin.Body)
	}
	// D7: begin recorded FROM for every sender account, before the passkey.
	for _, id := range all {
		r, _ := h.st.GetRequest(context.Background(), id)
		if r.FromConfirmedAt == nil || r.Status != store.StatusPending {
			t.Fatalf("%s after begin: status %s, from confirmed %v", id, r.Status, r.FromConfirmedAt)
		}
	}
	res := s.bulkApprove(all)
	if res.Code != http.StatusOK {
		t.Fatalf("bulk approve = %d %s", res.Code, res.Body)
	}
	var out struct {
		Approved int `json:"approved"`
		Results  []struct{ ID, Status string }
	}
	_ = json.Unmarshal([]byte(res.Body), &out)
	if out.Approved != 5 || len(out.Results) != 5 {
		t.Fatalf("results = %s", res.Body)
	}
	for _, id := range all {
		if h.status(id) != store.StatusApproved {
			t.Errorf("%s = %s, want approved", id, h.status(id))
		}
	}
}

func TestBulkReceiptsPerItem(t *testing.T) {
	h := newHarness(t)
	s := h.apiLogin()
	cs := h.sends(work, 4, "r")
	if r := s.bulkApprove(ids(cs...)); r.Code != http.StatusOK {
		t.Fatalf("bulk = %d %s", r.Code, r.Body)
	}
	seen := map[string]bool{}
	for _, c := range cs {
		st, err := h.client.Status(context.Background(), c.RequestID)
		if err != nil || st.Receipt == nil {
			t.Fatalf("%s: no receipt (%v)", c.RequestID, err)
		}
		if err := receipt.Verify(h.pub, *st.Receipt, h.want(c.RequestID, api.KindEmailSend, c.PayloadSHA256)); err != nil {
			t.Errorf("receipt of %s does not verify for its own request: %v", c.RequestID, err)
		}
		if seen[st.Receipt.Signature] {
			t.Errorf("two requests share a receipt signature")
		}
		seen[st.Receipt.Signature] = true
		// A receipt for one item is not good for another.
		other := cs[0].RequestID
		if c.RequestID == other {
			other = cs[1].RequestID
		}
		if err := receipt.Verify(h.pub, *st.Receipt, h.want(other, api.KindEmailSend, c.PayloadSHA256)); err == nil {
			t.Errorf("receipt of %s verifies for %s", c.RequestID, other)
		}
	}
}

func TestBulkRejectsStaleClientSha(t *testing.T) {
	h := newHarness(t)
	s := h.apiLogin()
	cs := h.sends(work, 3, "s")
	items := s.rendered(ids(cs...)...)
	items[1]["payload_sha256"] = sum("what the client thinks it rendered")
	r := s.post(qapi+"bulk/begin", map[string]any{"items": items, "confirm_from": []string{work.ID}})
	if r.Code != http.StatusConflict || errCode(t, r) != "changed" || !strings.Contains(r.Body, "This request changed. Review it again.") {
		t.Fatalf("stale sha = %d %s", r.Code, r.Body)
	}
	for _, c := range cs {
		if rq, _ := h.st.GetRequest(context.Background(), c.RequestID); rq.FromConfirmedAt != nil || rq.Status != store.StatusPending {
			t.Errorf("%s was touched by a refused begin: %+v", c.RequestID, rq)
		}
	}
	// A missing sha is refused outright.
	items[1]["payload_sha256"] = ""
	if r := s.post(qapi+"bulk/begin", map[string]any{"items": items, "confirm_from": []string{work.ID}}); r.Code != http.StatusBadRequest {
		t.Errorf("missing sha = %d %s", r.Code, r.Body)
	}
}

func TestBulkRejectsChangedItem(t *testing.T) {
	h := newHarness(t)
	s := h.apiLogin()
	cs := h.sends(work, 3, "c")
	a, begin := s.bulkAssertion(ids(cs...))
	if a == nil {
		t.Fatalf("begin = %d %s", begin.Code, begin.Body)
	}
	// One item changes between begin and the passkey.
	h.tamper(cs[2].RequestID, func(r *store.Request) { r.PayloadSHA256 = sum("changed under the owner") })
	r := s.do(http.MethodPost, qapi+"bulk/finish", a, nil)
	if r.Code != http.StatusConflict || errCode(t, r) != "changed" {
		t.Fatalf("finish after a change = %d %s", r.Code, r.Body)
	}
	for _, c := range cs {
		if h.status(c.RequestID) != store.StatusPending {
			t.Errorf("%s = %s: the whole bulk must be rejected", c.RequestID, h.status(c.RequestID))
		}
	}
}

func TestBulkRejectsExpiredItem(t *testing.T) {
	h := newHarness(t)
	s := h.apiLogin()
	old := h.create(sendBody(work, sendOpts{Draft: "old"}))
	h.advance(10 * time.Minute)
	fresh := h.create(sendBody(work, sendOpts{Draft: "fresh"}))
	items := s.rendered(old.RequestID, fresh.RequestID)
	h.advance(6 * time.Minute) // old is 16 minutes old, fresh 6
	r := s.post(qapi+"bulk/begin", map[string]any{"items": items, "confirm_from": []string{work.ID}})
	if r.Code != http.StatusConflict || errCode(t, r) != "expired" || !strings.Contains(r.Body, old.RequestID) {
		t.Fatalf("bulk with an expired item = %d %s", r.Code, r.Body)
	}
	if h.status(fresh.RequestID) != store.StatusPending {
		t.Error("the fresh item was decided")
	}
	if rq, _ := h.st.GetRequest(context.Background(), fresh.RequestID); rq.FromConfirmedAt != nil {
		t.Error("FROM was recorded for a refused bulk")
	}
}

func TestBulkRejectsBatchChild(t *testing.T) {
	h := newHarness(t)
	s := h.apiLogin()
	_, kids, _ := h.batchOf(work, "k1", "k2")
	loose := h.create(sendBody(work, sendOpts{Draft: "loose"}))
	q := s.queueItems()
	if q[kids[0].RequestID]["batch_child_of"] == nil {
		t.Fatalf("the queue does not mark a batch child: %v", q[kids[0].RequestID])
	}
	r := s.post(qapi+"bulk/begin", map[string]any{
		"items":        s.rendered(kids[0].RequestID, loose.RequestID),
		"confirm_from": []string{work.ID},
	})
	if r.Code != http.StatusConflict || errCode(t, r) != "batch_child" || !strings.Contains(r.Body, kids[0].RequestID) {
		t.Fatalf("bulk with a batch child = %d %s", r.Code, r.Body)
	}
	// The batch itself is decided on its own page too.
	var batchID string
	for id, it := range q {
		if it["kind"] == api.KindEmailSendBatch {
			batchID = id
		}
	}
	if r := s.post(qapi+"bulk/begin", map[string]any{"items": s.rendered(batchID), "confirm_from": []string{work.ID}}); errCode(t, r) != "not_bulk" {
		t.Errorf("bulk of a batch = %d %s", r.Code, r.Body)
	}
}

func TestBulkCapIs25(t *testing.T) {
	h := newHarness(t)
	s := h.apiLogin()
	cs := h.sends(work, 26, "cap")
	all := ids(cs...)
	if r := s.bulkBegin(all); r.Code != http.StatusBadRequest || errCode(t, r) != "too_many" {
		t.Fatalf("26 items = %d %s", r.Code, r.Body)
	}
	if r := s.bulkApprove(all[:25]); r.Code != http.StatusOK {
		t.Fatalf("25 items = %d %s", r.Code, r.Body)
	}
	for _, id := range all[:25] {
		if h.status(id) != store.StatusApproved {
			t.Fatalf("%s = %s", id, h.status(id))
		}
	}
	if h.status(all[25]) != store.StatusPending {
		t.Error("the 26th was decided")
	}
}

func TestBulkReplayFails(t *testing.T) {
	h := newHarness(t)
	s := h.apiLogin()
	cs := h.sends(work, 2, "rp")
	a, begin := s.bulkAssertion(ids(cs...))
	if a == nil {
		t.Fatalf("begin = %d %s", begin.Code, begin.Body)
	}
	if r := s.do(http.MethodPost, qapi+"bulk/finish", a, nil); r.Code != http.StatusOK {
		t.Fatalf("finish = %d %s", r.Code, r.Body)
	}
	if r := s.do(http.MethodPost, qapi+"bulk/finish", a, nil); r.Code != http.StatusForbidden {
		t.Fatalf("replayed finish = %d %s, want 403", r.Code, r.Body)
	}
	// A bulk challenge does not approve a single request.
	other := h.create(sendBody(work, sendOpts{Draft: "other"}))
	a2, _ := s.bulkAssertion([]string{other.RequestID})
	if r := h.post("/approve/r/"+other.RequestID+"/finish", a2); r.Code == http.StatusOK {
		t.Fatalf("a bulk assertion approved a single request: %s", r.Body)
	}
	if h.status(other.RequestID) != store.StatusPending {
		t.Error("the single request was approved by a bulk challenge")
	}
}

func TestBulkRequiresAcksForLookalike(t *testing.T) {
	h := newHarness(t)
	s := h.apiLogin()
	twin := api.Sibling{AccountID: "acc_twin", Nickname: "Work2", Address: "alice@examp1e.com"}
	risky := h.create(sendBody(work, sendOpts{Draft: "risky", Siblings: []api.Sibling{twin}}))
	plain := h.create(sendBody(personal, sendOpts{Draft: "plain"}))
	both := []string{risky.RequestID, plain.RequestID}

	q := s.queueItems()
	if q[risky.RequestID]["requires_ack"] != true || q[plain.RequestID]["requires_ack"] != false {
		t.Fatalf("requires_ack: risky=%v plain=%v", q[risky.RequestID]["requires_ack"], q[plain.RequestID]["requires_ack"])
	}
	r := s.bulkBegin(both)
	if r.Code != http.StatusConflict || errCode(t, r) != "ack_required" || !strings.Contains(r.Body, risky.RequestID) || strings.Contains(r.Body, plain.RequestID+`","code"`) {
		t.Fatalf("no ack = %d %s", r.Code, r.Body)
	}
	if rq, _ := h.st.GetRequest(context.Background(), risky.RequestID); rq.FromConfirmedAt != nil {
		t.Error("FROM was recorded before the acknowledgment")
	}
	// An ack for a request with no warning is refused: acks exist only for
	// the existing look-alike signal.
	if r := s.bulkBegin(both, risky.RequestID, plain.RequestID); r.Code != http.StatusBadRequest || errCode(t, r) != "ack_not_applicable" {
		t.Fatalf("ack for a clean request = %d %s", r.Code, r.Body)
	}
	if r := s.bulkApprove(both, risky.RequestID); r.Code != http.StatusOK {
		t.Fatalf("with the ack = %d %s", r.Code, r.Body)
	}
}

func TestBulkBeginRequiresAcksShownInReview(t *testing.T) {
	h := newHarness(t)
	s := h.apiLogin()
	twin := api.Sibling{AccountID: "acc_twin", Nickname: "Work2", Address: "alice@examp1e.com"}
	a := h.create(sendBody(work, sendOpts{Draft: "a", Siblings: []api.Sibling{twin}}))
	b := h.create(sendBody(personal, sendOpts{Draft: "b", Siblings: []api.Sibling{{AccountID: "acc_t2", Nickname: "P2", Address: "alice.doe@gmai1.example"}}}))
	both := []string{a.RequestID, b.RequestID}
	// The warning of each is in the view the owner reviewed; an ack for one
	// does not cover the other.
	q := s.queueItems()
	for _, id := range both {
		if ws, _ := q[id]["warnings"].([]any); len(ws) == 0 {
			t.Fatalf("%s shows no warning in review", id)
		}
	}
	r := s.bulkBegin(both, a.RequestID)
	if r.Code != http.StatusConflict || errCode(t, r) != "ack_required" || !strings.Contains(r.Body, b.RequestID) || strings.Contains(r.Body, a.RequestID+`","code"`) {
		t.Fatalf("partial acks = %d %s", r.Code, r.Body)
	}
	// An unknown id is no ack at all.
	if r := s.bulkBegin(both, a.RequestID, b.RequestID, "apr_other"); r.Code != http.StatusBadRequest {
		t.Fatalf("an ack for an unknown request = %d %s", r.Code, r.Body)
	}
	if r := s.bulkApprove(both, a.RequestID, b.RequestID); r.Code != http.StatusOK {
		t.Fatalf("every ack = %d %s", r.Code, r.Body)
	}
}

func TestBulkRecordsFromForEverySenderAccount(t *testing.T) {
	h := newHarness(t)
	s := h.apiLogin()
	w := h.sends(work, 1, "f")
	p := h.sends(personal, 1, "g")
	all := ids(append(w, p...)...)
	// Leaving a sender account out of confirm_from is refused, and nothing is recorded.
	items := s.rendered(all...)
	for name, from := range map[string][]string{"none": nil, "one account": {work.ID}, "extra": {work.ID, personal.ID, "acc_other"}} {
		r := s.post(qapi+"bulk/begin", map[string]any{"items": items, "confirm_from": from})
		if r.Code != http.StatusConflict {
			t.Errorf("%s: %d %s, want 409", name, r.Code, r.Body)
		}
	}
	for _, id := range all {
		if rq, _ := h.st.GetRequest(context.Background(), id); rq.FromConfirmedAt != nil {
			t.Errorf("%s: FROM recorded by a refused begin", id)
		}
	}
	if r := s.bulkBegin(all); r.Code != http.StatusOK || !strings.Contains(r.Body, work.ID) || !strings.Contains(r.Body, personal.ID) {
		t.Fatalf("begin = %d %s", r.Code, r.Body)
	}
	for _, id := range all {
		if rq, _ := h.st.GetRequest(context.Background(), id); rq.FromConfirmedAt == nil {
			t.Errorf("%s: FROM not recorded for its sending account", id)
		}
	}
}

func TestBulkHourlyCapWarning(t *testing.T) {
	h := newHarness(t)
	s := h.apiLogin()
	var cs []api.CreateResponse
	for i := 0; i < 4; i++ {
		d := fmt.Sprintf("cap%d", i)
		cs = append(cs, h.create(sendBody(work, sendOpts{Draft: d, To: []string{d + "@e.example"}, HourlyCap: 5, Sent: 3})))
	}
	roomy := h.create(sendBody(personal, sendOpts{Draft: "roomy", HourlyCap: 30, Sent: 1}))
	all := append(ids(cs...), roomy.RequestID)
	r := s.bulkBegin(all)
	if r.Code != http.StatusOK {
		t.Fatalf("begin = %d %s", r.Code, r.Body)
	}
	var out struct {
		Caps []struct {
			AccountID    string `json:"account_id"`
			Selected     int    `json:"selected"`
			HourlyCap    int    `json:"hourly_cap"`
			SentThisHour int    `json:"sent_this_hour"`
			OverBy       int    `json:"over_by"`
		} `json:"cap_warnings"`
	}
	_ = json.Unmarshal([]byte(r.Body), &out)
	if len(out.Caps) != 1 || out.Caps[0].AccountID != work.ID || out.Caps[0].Selected != 4 || out.Caps[0].OverBy != 2 || out.Caps[0].HourlyCap != 5 {
		t.Fatalf("cap warnings = %s", r.Body)
	}
	// It warns; it does not block.
	if r := s.bulkApprove(all); r.Code != http.StatusOK {
		t.Fatalf("approve despite the warning = %d %s", r.Code, r.Body)
	}
}

// A Microsoft-style request (re-serialised on send, a work account) renders
// through the same views as any other: nothing in the API names a provider.
func TestQueueAPIProviderNeutral(t *testing.T) {
	h := newHarness(t)
	s := h.apiLogin()
	ms := acct{"acc_ms", "Contoso", "dana@contoso.example", "Dana", 2, "#0F6CBD", "stripes"}
	c := h.create(sendBody(ms, sendOpts{Semantic: true, Draft: "ms"}))
	it := s.queueItems()[c.RequestID]
	mail, _ := it["mail"].(map[string]any)
	if mail == nil || mail["semantic"] != true {
		t.Fatalf("a re-serialising provider's view does not say so: %v", it)
	}
	from, _ := it["from"].(map[string]any)
	if from["address"] != "dana@contoso.example" || from["color"] != "#0f6cbd" {
		t.Fatalf("from = %v", from)
	}
	if r := s.bulkApprove([]string{c.RequestID}); r.Code != http.StatusOK {
		t.Fatalf("bulk approve = %d %s", r.Code, r.Body)
	}
}
