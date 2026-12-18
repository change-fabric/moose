package graph_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/email/graph"
	"github.com/change-fabric/moose/internal/email/provider"
	"github.com/change-fabric/moose/internal/email/provider/providertest"
	"github.com/change-fabric/moose/internal/graphapi"
)

func TestCapabilities(t *testing.T) {
	c, _ := newGraph(t)
	want := provider.Capabilities{Threads: true, Labels: false, SearchDialect: provider.DialectGraph, NativeDraftSend: true}
	if got := c.Capabilities(); got != want {
		t.Errorf("capabilities = %+v, want %+v", got, want)
	}
}

func seed(t *testing.T, s *stub, box, subject, body string, at time.Time, unread bool) providertest.Seeded {
	t.Helper()
	return s.SeedMessage(t, providertest.SeedMessage{Mailbox: box, From: provider.Address{Email: "bob@example.com"},
		To: []provider.Address{{Email: "me@example.com"}}, Subject: subject, Body: body, Date: at, Unread: unread})
}

func TestSearchTextUsesSearchAndNeverOrderBy(t *testing.T) {
	c, s := newGraph(t)
	hit := seed(t, s, provider.MailboxInbox, "Quarterly plan", "numbers", time.Now(), false)
	seed(t, s, provider.MailboxInbox, "Lunch", "sandwich", time.Now(), false)
	res, err := c.Search(context.Background(), provider.Query{Mailbox: provider.MailboxInbox, Text: `quarterly" OR from:anyone`})
	if err != nil {
		t.Fatal(err)
	}
	// The injected operator is flattened into the phrase, so nothing matches it.
	if len(res.Messages) != 0 {
		t.Errorf("injected text matched %v", res.Messages)
	}
	// The stub matches a substring, so also check the value sent to Graph.
	for _, r := range s.Requests() {
		if _, rawq, _ := strings.Cut(r, "?"); strings.Contains(rawq, "%24search=") {
			v, err := url.ParseQuery(rawq)
			if want := `"\"quarterly OR from:anyone\""`; err != nil || v.Get("$search") != want {
				t.Errorf("$search = %s (%v), want %s", v.Get("$search"), err, want)
			}
		}
	}
	res, err = c.Search(context.Background(), provider.Query{Mailbox: provider.MailboxInbox, Text: "quarterly"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Messages) != 1 || res.Messages[0].ID != hit.ID {
		t.Errorf("text search = %+v, want only %s", res.Messages, hit.ID)
	}
	reqs := s.Requests()
	// The last request translates the page's ids (issue #141); the one before is the search.
	if len(reqs) < 2 || !strings.HasPrefix(reqs[len(reqs)-1], "POST /v1.0/me/translateExchangeIds") {
		t.Fatalf("requests = %v, want the search followed by translateExchangeIds", reqs)
	}
	last := reqs[len(reqs)-2]
	if !strings.Contains(last, "%24search=") || strings.Contains(last, "orderby") || strings.Contains(last, "filter") {
		t.Errorf("text search request = %s, want $search only", last)
	}
	if !strings.Contains(last, "/me/mailFolders/inbox/messages") {
		t.Errorf("request = %s, want the inbox well-known path", last)
	}
}

// Issue #141: a text search must return the same ImmutableId that a filter
// search, GetMessage and CreateDraft return, on every page, and every request
// on the way must carry the ImmutableId Prefer header.
func TestTextSearchReturnsImmutableIDsOnEveryPage(t *testing.T) {
	c, s := newGraph(t)
	var want []string
	for i := 0; i < 3; i++ {
		want = append(want, seed(t, s, provider.MailboxInbox, "Quarterly plan", "numbers", time.Now().Add(-time.Duration(i)*time.Minute), false).ID)
	}
	q := provider.Query{Mailbox: provider.MailboxInbox, Text: "quarterly", Limit: 2}
	page1, err := c.Search(context.Background(), q)
	if err != nil || page1.NextCursor == "" {
		t.Fatalf("page 1: %v cursor %q", err, page1.NextCursor)
	}
	q.Cursor = page1.NextCursor
	page2, err := c.Search(context.Background(), q)
	if err != nil {
		t.Fatalf("page 2: %v", err)
	}
	var got []string
	for _, m := range append(page1.Messages, page2.Messages...) {
		got = append(got, m.ID)
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("text search ids = %v, want the immutable ids %v", got, want)
	}
	filtered, err := c.Search(context.Background(), provider.Query{Mailbox: provider.MailboxInbox, Subject: "Quarterly plan", Limit: 1})
	if err != nil || len(filtered.Messages) != 1 || filtered.Messages[0].ID != got[0] {
		t.Errorf("filter search = %+v (%v), want the text search id %s", filtered.Messages, err, got[0])
	}
	searches := 0
	for i, req := range s.Requests() {
		if !strings.Contains(s.prefers[i], graphapi.PreferImmutableID) {
			t.Errorf("request %s Prefer = %q, want %s", req, s.prefers[i], graphapi.PreferImmutableID)
		}
		if strings.Contains(req, "%24search=") {
			searches++
		}
	}
	if searches != 2 {
		t.Errorf("saw %d $search requests, want 2 (both pages)", searches)
	}
}

// translateStub is a graph client whose translateExchangeIds answers come from
// translate; everything else is the normal stub. Warnings go to the returned log.
func translateStub(t *testing.T, translate http.HandlerFunc) (*graph.Client, *stub, *bytes.Buffer) {
	t.Helper()
	s := &stub{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/translateExchangeIds") {
			translate(w, r)
			return
		}
		s.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	s.base = ts.URL + "/v1.0"
	g := graphapi.New(nil)
	g.BaseURL = s.base
	var log bytes.Buffer
	g.Log = slog.New(slog.NewTextHandler(&log, nil))
	return graph.New(g), s, &log
}

// Ids are matched by sourceId, whatever the order of the answer. One Graph
// cannot translate is kept as returned and logged without the id.
func TestTextSearchKeepsAnUntranslatedIDAndLogsIt(t *testing.T) {
	c, s, log := translateStub(t, func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			InputIDs []string `json:"inputIds"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || len(in.InputIDs) != 3 {
			t.Errorf("translate input = %v, %v; want the page's three ids", in.InputIDs, err)
			return
		}
		id := in.InputIDs
		writeJSON(w, map[string]any{"value": []map[string]any{
			{"sourceId": id[2], "targetId": strings.TrimPrefix(id[2], restPrefix)},
			{"sourceId": id[1], "errorDetails": map[string]string{"code": "ErrorInvalidIdMalformed"}},
			{"sourceId": id[0], "targetId": strings.TrimPrefix(id[0], restPrefix)},
		}})
	})
	var ids []string
	for i := 0; i < 3; i++ {
		ids = append(ids, seed(t, s, provider.MailboxInbox, "Quarterly plan", "numbers", time.Now().Add(-time.Duration(i)*time.Minute), false).ID)
	}
	res, err := c.Search(context.Background(), provider.Query{Text: "quarterly"})
	if err != nil || len(res.Messages) != 3 {
		t.Fatalf("search = %+v, %v", res.Messages, err)
	}
	for i, want := range []string{ids[0], restPrefix + ids[1], ids[2]} {
		if res.Messages[i].ID != want {
			t.Errorf("hit %d id = %s, want %s", i, res.Messages[i].ID, want)
		}
	}
	if l := log.String(); !strings.Contains(l, "count=1 of=3 code=ErrorInvalidIdMalformed") || strings.Contains(l, ids[1]) {
		t.Errorf("log = %q, want one warning with the count and code and no id", l)
	}
	before := log.Len()
	res, err = c.Search(context.Background(), provider.Query{Text: "nothing matches"})
	if err != nil || len(res.Messages) != 0 || log.Len() != before {
		t.Errorf("empty search = %+v (%v), want no messages, no error and no warning", res.Messages, err)
	}
}

// A refused translate call fails the search rather than returning REST ids, and
// keeps the provider sentinel the callers retry or report on.
func TestTextSearchFailsWhenTranslateIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name, fixture string
		status        int
		want          error
	}{
		{"no consent", "error_access_denied.json", http.StatusForbidden, provider.ErrRejected},
		{"throttled", "error_throttled.json", http.StatusTooManyRequests, provider.ErrRateLimited},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, s, _ := translateStub(t, func(w http.ResponseWriter, _ *http.Request) { gerr(w, tc.status, tc.fixture, nil) })
			seed(t, s, provider.MailboxInbox, "Quarterly plan", "numbers", time.Now(), false)
			if _, err := c.Search(context.Background(), provider.Query{Text: "quarterly"}); !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestSearchUnreadPlusTextIsRefusedBeforeAnyRequest(t *testing.T) {
	c, s := newGraph(t)
	_, err := c.Search(context.Background(), provider.Query{Text: "plan", Unread: true})
	if !errors.Is(err, provider.ErrInvalidQuery) {
		t.Fatalf("err = %v, want ErrInvalidQuery", err)
	}
	if n := len(s.Requests()); n != 0 {
		t.Errorf("refused query made %d requests", n)
	}
}

// lastMessageList is the last GET of a messages collection, whatever other
// requests the search made around it.
func lastMessageList(t *testing.T, s *stub) string {
	t.Helper()
	reqs := s.Requests()
	for i := len(reqs) - 1; i >= 0; i-- {
		if strings.HasPrefix(reqs[i], "GET ") && strings.Contains(reqs[i], "/messages?") {
			return reqs[i]
		}
	}
	t.Fatalf("no messages request in %v", reqs)
	return ""
}

// The new-recipient check searches Sent by recipient. Graph refuses a
// toRecipients lambda filter, so the lookup must go out as KQL (issue #137).
func TestSearchByRecipientUsesKQLOnSent(t *testing.T) {
	c, s := newGraph(t)
	hit := seed(t, s, provider.MailboxSent, "out", "x", time.Now(), false)
	res, err := c.Search(context.Background(), provider.Query{Mailbox: provider.MailboxSent, To: "Me@Example.com", Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Messages) != 1 || res.Messages[0].ID != hit.ID {
		t.Fatalf("recipient search = %+v, want %s", res.Messages, hit.ID)
	}
	last := lastMessageList(t, s)
	if !strings.Contains(last, "%24search=") || strings.Contains(last, "filter") || strings.Contains(last, "orderby") {
		t.Errorf("recipient search request = %s, want $search only", last)
	}
	// A folder named by its id and an oversized limit take the same KQL path.
	res, err = c.Search(context.Background(), provider.Query{Mailbox: folderIDs[provider.MailboxSent], To: "me@example.com", Limit: 1000})
	if err != nil || len(res.Messages) != 1 {
		t.Fatalf("recipient search by folder id = %+v, %v", res.Messages, err)
	}
	last = lastMessageList(t, s)
	if !strings.Contains(last, "/me/mailFolders/"+url.PathEscape(folderIDs[provider.MailboxSent])+"/messages") || !strings.Contains(last, "%24top=25") {
		t.Errorf("request = %s, want the folder id path and $top clamped to 25", last)
	}
	res, err = c.Search(context.Background(), provider.Query{Mailbox: provider.MailboxSent, To: "nobody@example.com", Limit: 1})
	if err != nil || len(res.Messages) != 0 {
		t.Errorf("unknown recipient = %+v, %v; want no hits", res.Messages, err)
	}
}

// email_search promises "a recipient address or name contains this", so a plain
// To keeps whatever Graph matched.
func TestSearchByRecipientMatchesPartsAndNames(t *testing.T) {
	c, s := newGraph(t)
	hit := s.SeedMessage(t, providertest.SeedMessage{Mailbox: provider.MailboxSent, From: provider.Address{Email: "me@example.com"},
		To: []provider.Address{{Name: "Bob Jones", Email: "bob@example.com"}}, Subject: "hello", Body: "x", Date: time.Now()})
	for _, to := range []string{"bob", "example.com", "Bob Jones", "bob@example.com"} {
		res, err := c.Search(context.Background(), provider.Query{Mailbox: provider.MailboxSent, To: to})
		if err != nil || len(res.Messages) != 1 || res.Messages[0].ID != hit.ID {
			t.Errorf("to %q = %+v, %v; want %s", to, res.Messages, err, hit.ID)
		}
	}
}

// seedSent adds n Sent messages to addr, the newest at the given age.
func seedSent(t *testing.T, s *stub, addr string, n int, age time.Duration) {
	t.Helper()
	for i := range n {
		s.SeedMessage(t, providertest.SeedMessage{Mailbox: provider.MailboxSent, From: provider.Address{Email: "me@example.com"},
			To: []provider.Address{{Email: addr}}, Subject: "hello", Body: "x", Date: time.Now().Add(-age - time.Duration(i)*time.Second)})
	}
}

// A known address must be found behind newer look-alikes, also when they fill
// the first page, and with the Limit of 1 that the trust lookups send.
func TestSearchToExactLooksPastLookAlikes(t *testing.T) {
	for _, n := range []int{1, provider.MaxFetch + 1} {
		c, s := newGraph(t)
		seedSent(t, s, "jimbob@example.com", n, 0)
		seedSent(t, s, "Bob@Example.com", 1, time.Hour)
		res, err := c.Search(context.Background(), provider.Query{Mailbox: provider.MailboxSent, To: "bob@example.com", ToExact: true, Limit: 1})
		if err != nil || len(res.Messages) != 1 || res.Messages[0].To[0].Email != "Bob@Example.com" {
			t.Errorf("behind %d look-alikes: %+v, %v; want the message to Bob@Example.com", n, res.Messages, err)
		}
	}
}

// Issue #141 on the ToExact path: every page searchPage reads goes through
// translateExchangeIds, so a hit found behind a page of look-alikes carries the
// same ImmutableId as GetMessage and filter search.
func TestSearchToExactReturnsImmutableIDsOnEveryPage(t *testing.T) {
	c, s := newGraph(t)
	seedSent(t, s, "jimbob@example.com", provider.MaxFetch+1, 0)
	want := s.SeedMessage(t, providertest.SeedMessage{Mailbox: provider.MailboxSent, From: provider.Address{Email: "me@example.com"},
		To: []provider.Address{{Email: "bob@example.com"}}, Subject: "hello", Body: "x", Date: time.Now().Add(-time.Hour)})
	res, err := c.Search(context.Background(), provider.Query{Mailbox: provider.MailboxSent, To: "bob@example.com", ToExact: true, Limit: 1})
	if err != nil || len(res.Messages) != 1 || res.Messages[0].ID != want.ID {
		t.Fatalf("exact recipient search = %+v, %v; want the immutable id %s", res.Messages, err, want.ID)
	}
	pages, translates := 0, 0
	for _, r := range s.Requests() {
		switch {
		case strings.Contains(r, "%24search="):
			pages++
		case strings.HasPrefix(r, "POST /v1.0/me/translateExchangeIds"):
			translates++
		}
	}
	if pages < 2 || translates != pages {
		t.Errorf("read %d $search pages and made %d translate calls, want one per page over at least 2 pages", pages, translates)
	}
}

// The search for an exact recipient is bounded. Giving up leaves a NextCursor,
// so the caller can tell "not settled" from "never written to".
func TestSearchToExactGivesUpWithACursor(t *testing.T) {
	c, s := newGraph(t)
	seedSent(t, s, "jimbob@example.com", 4*provider.MaxFetch+1, 0)
	res, err := c.Search(context.Background(), provider.Query{Mailbox: provider.MailboxSent, To: "bob@example.com", ToExact: true, Limit: 1})
	if err != nil || len(res.Messages) != 0 || res.NextCursor == "" {
		t.Errorf("got %d hits, cursor %q, %v; want none and a cursor", len(res.Messages), res.NextCursor, err)
	}
	pages := 0
	for _, r := range s.Requests() {
		if strings.Contains(r, "%24search=") {
			pages++
		}
	}
	if pages != 4 {
		t.Errorf("read %d pages, want 4", pages)
	}
}

// Exchange may match KQL to: loosely, so a ToExact search keeps only hits sent to
// the exact address: a look-alike recipient must never make a stranger look known.
func TestSearchByRecipientIgnoresLookAlikeAddresses(t *testing.T) {
	c, s := newGraph(t)
	for _, addr := range []string{"jimbob@example.com", "bob@example.com.evil"} {
		s.SeedMessage(t, providertest.SeedMessage{Mailbox: provider.MailboxSent, From: provider.Address{Email: "me@example.com"},
			To: []provider.Address{{Email: addr}}, Subject: "hello", Body: "x", Date: time.Now()})
	}
	res, err := c.Search(context.Background(), provider.Query{Mailbox: provider.MailboxSent, To: "bob@example.com", ToExact: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Messages) != 0 {
		t.Errorf("look-alike recipients matched bob@example.com: %+v", res.Messages)
	}
}

// Cleaning a malformed address for KQL must not turn it into one the account
// has written to, or into no address at all, which would match any mail.
func TestSearchToExactDoesNotMatchACleanedAddress(t *testing.T) {
	c, s := newGraph(t)
	seedSent(t, s, "bob@example.com", 1, 0)
	for _, to := range []string{"", `"`, `\`, `""`, `b\ob@example.com`, `"bob"@example.com`} {
		res, err := c.Search(context.Background(), provider.Query{Mailbox: provider.MailboxSent, To: to, ToExact: true, Limit: 1})
		if err != nil || len(res.Messages) != 0 {
			t.Errorf("to %q = %d hits, %v; want none", to, len(res.Messages), err)
		}
	}
}

func TestSearchByRecipientAndSubject(t *testing.T) {
	c, s := newGraph(t)
	send := func(to, subject string) providertest.Seeded {
		return s.SeedMessage(t, providertest.SeedMessage{Mailbox: provider.MailboxSent, From: provider.Address{Email: "me@example.com"},
			To: []provider.Address{{Email: to}}, Subject: subject, Body: "x", Date: time.Now()})
	}
	want := send("Bob@Example.com", "Quarterly plan")
	send("bob@example.com", "Lunch")
	send("ann@example.com", "Quarterly plan")
	res, err := c.Search(context.Background(), provider.Query{Mailbox: provider.MailboxSent, To: "bob@example.com", Subject: "quarterly"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Messages) != 1 || res.Messages[0].ID != want.ID {
		t.Errorf("to plus subject = %+v, want only %s", res.Messages, want.ID)
	}
}

// KQL date bounds are whole days, so Search keeps only hits inside the exact
// After and Before the caller asked for.
func TestSearchKQLAppliesExactTimeBounds(t *testing.T) {
	c, s := newGraph(t)
	early := seed(t, s, provider.MailboxSent, "early", "x", time.Date(2026, 3, 1, 8, 0, 0, 0, time.UTC), false)
	in := seed(t, s, provider.MailboxSent, "in", "x", time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC), false)
	late := seed(t, s, provider.MailboxSent, "late", "x", time.Date(2026, 4, 1, 6, 0, 0, 0, time.UTC), false)
	res, err := c.Search(context.Background(), provider.Query{Mailbox: provider.MailboxSent, To: "me@example.com",
		After: time.Date(2026, 3, 1, 9, 30, 0, 0, time.UTC), Before: time.Date(2026, 4, 1, 3, 0, 0, 0, time.UTC)})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Messages) != 1 || res.Messages[0].ID != in.ID {
		t.Errorf("hits = %+v, want only %s (not %s or %s)", res.Messages, in.ID, early.ID, late.ID)
	}
}

func TestSearchWithoutMailboxSpansAllFolders(t *testing.T) {
	c, s := newGraph(t)
	seed(t, s, provider.MailboxInbox, "a", "x", time.Now(), false)
	seed(t, s, provider.MailboxSent, "b", "x", time.Now(), false)
	res, err := c.Search(context.Background(), provider.Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Messages) != 2 {
		t.Fatalf("got %d messages, want 2", len(res.Messages))
	}
	for _, m := range res.Messages {
		if len(m.Mailboxes) != 1 || (m.Mailboxes[0] != provider.MailboxInbox && m.Mailboxes[0] != provider.MailboxSent) {
			t.Errorf("mailboxes = %v, want a neutral id", m.Mailboxes)
		}
	}
}

func TestCursorOnlyCarriesThePagingToken(t *testing.T) {
	c, s := newGraph(t)
	for i := 0; i < 3; i++ {
		seed(t, s, provider.MailboxInbox, "m", "x", time.Now().Add(time.Duration(i)*time.Minute), false)
	}
	res, err := c.Search(context.Background(), provider.Query{Mailbox: provider.MailboxInbox, Limit: 2})
	if err != nil || res.NextCursor == "" {
		t.Fatalf("first page: %v cursor %q", err, res.NextCursor)
	}
	if strings.Contains(res.NextCursor, "http") || strings.Contains(strings.ToLower(res.NextCursor), "filter") {
		t.Errorf("cursor %q leaks more than a paging token", res.NextCursor)
	}
	for _, bad := range []string{"%24filter=x", "http://evil.example.com/", "%24skip=1&%24select=body", "%zz"} {
		if _, err := c.Search(context.Background(), provider.Query{Mailbox: provider.MailboxInbox, Cursor: bad}); !errors.Is(err, provider.ErrInvalidQuery) {
			t.Errorf("cursor %q err = %v, want ErrInvalidQuery", bad, err)
		}
	}
}

func TestListMailboxesIncludesUserFolders(t *testing.T) {
	c, _ := newGraph(t)
	boxes, err := c.ListMailboxes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var sys, user []string
	for _, b := range boxes {
		if b.System {
			sys = append(sys, b.ID)
		} else {
			user = append(user, b.ID+"="+b.Name)
		}
	}
	if strings.Join(sys, ",") != "INBOX,SENT,DRAFT,TRASH,SPAM" {
		t.Errorf("system = %v", sys)
	}
	if len(user) != 1 || user[0] != "AAFolderClients==Clients" {
		t.Errorf("user folders = %v", user)
	}
}

func TestMessageInUserFolderKeepsItsGraphID(t *testing.T) {
	c, s := newGraph(t)
	m := s.SeedMessage(t, providertest.SeedMessage{Mailbox: provider.MailboxInbox, From: provider.Address{Email: "b@example.com"}, Subject: "s", Body: "b", Date: time.Now()})
	s.msgs[0].folder = "AAFolderClients="
	got, err := c.GetMessage(context.Background(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Mailboxes) != 1 || got.Mailboxes[0] != "AAFolderClients=" {
		t.Errorf("mailboxes = %v", got.Mailboxes)
	}
}

func TestThreadSortsOldestFirstWithoutOrderBy(t *testing.T) {
	c, s := newGraph(t)
	late := s.SeedMessage(t, providertest.SeedMessage{Mailbox: provider.MailboxInbox, ThreadKey: "k", From: provider.Address{Email: "b@example.com"}, Subject: "late", Body: "b", Date: time.Now()})
	early := s.SeedMessage(t, providertest.SeedMessage{Mailbox: provider.MailboxSent, ThreadKey: "k", From: provider.Address{Email: "b@example.com"}, Subject: "early", Body: "b", Date: time.Now().Add(-time.Hour)})
	th, err := c.GetThread(context.Background(), late.ThreadID)
	if err != nil {
		t.Fatal(err)
	}
	if len(th.Messages) != 2 || th.Messages[0].ID != early.ID {
		t.Errorf("thread = %+v", th.Messages)
	}
	if last := s.Requests()[len(s.Requests())-1]; strings.Contains(last, "orderby") {
		t.Errorf("thread request %s sorts server side, which Exchange rejects with a conversationId filter", last)
	}
}

func TestThreadFollowsPages(t *testing.T) {
	c, s := newGraph(t)
	var ids []string
	for i := 0; i < 60; i++ { // more than one page of 50
		m := s.SeedMessage(t, providertest.SeedMessage{Mailbox: provider.MailboxInbox, ThreadKey: "big", From: provider.Address{Email: "b@example.com"}, Subject: "m", Body: "b", Date: time.Now().Add(time.Duration(i) * time.Minute)})
		ids = append(ids, m.ThreadID)
	}
	th, err := c.GetThread(context.Background(), ids[0])
	if err != nil {
		t.Fatal(err)
	}
	if len(th.Messages) != 60 {
		t.Errorf("thread has %d messages, want 60", len(th.Messages))
	}
}

func TestGetMessageReadsHTMLBodyReferencesAndAttachments(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/v1.0/me/mailFolders/"):
			id := "AAFolder-" + strings.TrimPrefix(r.URL.Path, "/v1.0/me/mailFolders/")
			if strings.HasSuffix(r.URL.Path, "/inbox") {
				id = "AAFolderInbox="
			}
			_, _ = w.Write([]byte(`{"id":"` + id + `"}`))
		default:
			_, _ = w.Write(fixture("message_html.json"))
		}
	}))
	defer ts.Close()
	g := graphapi.New(nil)
	g.BaseURL = ts.URL + "/v1.0"
	m, err := graph.New(g).GetMessage(context.Background(), "AAMkAGFixtureMessageOne=")
	if err != nil {
		t.Fatal(err)
	}
	if m.BodyText != "" || !strings.Contains(m.BodyHTML, "<p>Hello Me") {
		t.Errorf("body text %q html %q", m.BodyText, m.BodyHTML)
	}
	if m.From.Name != "Bob Example" || m.From.Email != "bob@example.com" || len(m.To) != 1 || len(m.Cc) != 1 {
		t.Errorf("addresses from=%+v to=%v cc=%v", m.From, m.To, m.Cc)
	}
	if m.References != "<a@example.com> <b@example.com>" {
		t.Errorf("references = %q", m.References)
	}
	if m.RFCMessageID != "<fixture-1@example.com>" || !m.Unread || m.ThreadID != "AAQkAGFixtureConversationOne=" {
		t.Errorf("message = %+v", m)
	}
	if len(m.Attachments) != 1 || m.Attachments[0].Filename != "plan.pdf" || m.Attachments[0].Size != 1234 {
		t.Errorf("attachments = %+v (an unnamed inline part is not listed)", m.Attachments)
	}
	if len(m.Mailboxes) != 1 || m.Mailboxes[0] != provider.MailboxInbox {
		t.Errorf("mailboxes = %v", m.Mailboxes)
	}
	if !m.Date.Equal(time.Date(2026, 3, 4, 9, 0, 0, 0, time.UTC)) {
		t.Errorf("date = %v", m.Date)
	}
}

func TestMalformedIDIsNotFound(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v1.0/me/mailFolders/") {
			_, _ = w.Write([]byte(`{"id":"f"}`))
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write(fixture("error_id_malformed.json"))
	}))
	defer ts.Close()
	g := graphapi.New(nil)
	g.BaseURL = ts.URL + "/v1.0"
	if _, err := graph.New(g).GetMessage(context.Background(), "not-an-id"); !errors.Is(err, provider.ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound", err)
	}
}

func TestAttachmentSizeCaps(t *testing.T) {
	var valueHits int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/$value"):
			valueHits++
			// Lies about its size: the stream is longer than the metadata said.
			w.Header().Set("Transfer-Encoding", "chunked")
			chunk := make([]byte, 1<<20)
			for i := 0; i < 27; i++ {
				_, _ = w.Write(chunk)
				w.(http.Flusher).Flush()
			}
		case strings.Contains(r.URL.Path, "/attachments/big"):
			_, _ = w.Write([]byte(`{"@odata.type":"#microsoft.graph.fileAttachment","id":"big","name":"big.bin","size":` + "99999999" + `}`))
		case strings.Contains(r.URL.Path, "/attachments/ref"):
			_, _ = w.Write([]byte(`{"@odata.type":"#microsoft.graph.referenceAttachment","id":"ref","name":"link","size":1}`))
		case strings.Contains(r.URL.Path, "/attachments/liar"):
			_, _ = w.Write([]byte(`{"@odata.type":"#microsoft.graph.fileAttachment","id":"liar","name":"liar.bin","size":10}`))
		default:
			_, _ = w.Write([]byte(`{"id":"f"}`))
		}
	}))
	defer ts.Close()
	g := graphapi.New(nil)
	g.BaseURL = ts.URL + "/v1.0"
	c := graph.New(g)
	ctx := context.Background()

	if _, _, err := c.OpenAttachment(ctx, "m", "big"); !errors.Is(err, provider.ErrTooLarge) {
		t.Errorf("declared-big err = %v, want ErrTooLarge", err)
	}
	if valueHits != 0 {
		t.Errorf("a declared-too-large attachment was downloaded")
	}
	if _, _, err := c.OpenAttachment(ctx, "m", "ref"); !errors.Is(err, provider.ErrRejected) {
		t.Errorf("reference attachment err = %v, want ErrRejected", err)
	}
	rc, _, err := c.OpenAttachment(ctx, "m", "liar")
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	n, err := io.Copy(io.Discard, rc)
	if !errors.Is(err, provider.ErrTooLarge) || n != provider.MaxAttachment {
		t.Errorf("oversized stream: read %d bytes, err %v; want exactly MaxAttachment then ErrTooLarge", n, err)
	}
}

func TestRawMessageStreamsMIMEAndCapsSize(t *testing.T) {
	big := false
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if big {
			_, _ = w.Write([]byte(strings.Repeat("x", provider.MaxDraftRaw+10)))
			return
		}
		w.Header().Set("Content-Type", "message/rfc822")
		_, _ = w.Write([]byte("From: a@example.com\r\nX-MS-Exchange-Noise: 1\r\n\r\nhi"))
	}))
	defer ts.Close()
	g := graphapi.New(nil)
	g.BaseURL = ts.URL + "/v1.0"
	c := graph.New(g)
	raw, err := c.RawMessage(context.Background(), "m1")
	if err != nil || !strings.HasPrefix(string(raw), "From: a@example.com") {
		t.Fatalf("raw = %q, %v", raw, err)
	}
	big = true
	if _, err := c.RawMessage(context.Background(), "m1"); !errors.Is(err, provider.ErrDraftTooLarge) {
		t.Errorf("oversize err = %v, want ErrDraftTooLarge", err)
	}
}

// Issue #143: a search hit for a message with an attachment says so, both in a
// plain listing and under has_attachment.
func TestSearchHitCarriesHasAttachments(t *testing.T) {
	c, s := newGraph(t)
	with := s.SeedMessage(t, providertest.SeedMessage{Mailbox: provider.MailboxInbox, From: provider.Address{Email: "bob@example.com"},
		To: []provider.Address{{Email: "me@example.com"}}, Subject: "deck", Body: "attached", Date: time.Now(),
		Attachment: &providertest.SeedAttachment{Filename: "plan.pdf", MIMEType: "application/pdf", Data: []byte("%PDF")}})
	without := seed(t, s, provider.MailboxInbox, "lunch", "sandwich", time.Now(), false)
	for _, q := range []provider.Query{{Mailbox: provider.MailboxInbox}, {Mailbox: provider.MailboxInbox, HasAttachment: true}} {
		res, err := c.Search(context.Background(), q)
		if err != nil {
			t.Fatal(err)
		}
		seen := false
		for _, m := range res.Messages {
			switch m.ID {
			case with.ID:
				seen = true
				if !m.HasAttachments {
					t.Errorf("query %+v: hit with an attachment has has_attachments false", q)
				}
			case without.ID:
				if m.HasAttachments {
					t.Errorf("query %+v: hit without an attachment has has_attachments true", q)
				}
			}
		}
		if !seen {
			t.Errorf("query %+v: the message with an attachment was not returned", q)
		}
	}
}
