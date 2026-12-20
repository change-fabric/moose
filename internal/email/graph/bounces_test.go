package graph_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/email/bounce"
	"github.com/change-fabric/moose/internal/email/graph"
	"github.com/change-fabric/moose/internal/email/provider"
	"github.com/change-fabric/moose/internal/graphapi"
)

// TestGraphFindBounces drives FindBounces against a recorded-shape Graph
// answer: the Exchange NDR fixture is the only $filter hit, an ordinary mail
// quoting the id is a $search hit, and both are read with /$value. Everything
// is GET; nothing is written. Live behavior is UNVERIFIED.
func TestGraphFindBounces(t *testing.T) {
	read := func(name string) string {
		b, err := os.ReadFile("../bounce/testdata/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	const sentID = "<7f3a9c21d04e4b58a1c2@example.com>"
	bodies := map[string]string{"ndr1": read("exchange_ndr.eml"), "plain1": read("unrelated.eml")}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && !strings.HasSuffix(r.URL.Path, "/translateExchangeIds") {
			t.Errorf("%s %s: a bounce search must be read-only", r.Method, r.URL.Path)
		}
		p := r.URL.Path
		switch {
		case strings.HasSuffix(p, "/mailFolders/inbox"):
			writeJSON(w, map[string]any{"id": "inboxid"})
		case strings.HasSuffix(p, "/mailFolders/sentitems"), strings.HasSuffix(p, "/mailFolders/drafts"),
			strings.HasSuffix(p, "/mailFolders/deleteditems"), strings.HasSuffix(p, "/mailFolders/junkemail"):
			writeJSON(w, map[string]any{"id": "other"})
		case strings.HasSuffix(p, "/mailFolders/inbox/messages"):
			if r.URL.Query().Get("$search") != "" {
				writeJSON(w, map[string]any{"value": []map[string]any{{"id": "plain1", "parentFolderId": "inboxid", "subject": "re: quoting", "receivedDateTime": "2026-11-25T12:05:00Z"}}})
				return
			}
			if !strings.Contains(r.URL.Query().Get("$filter"), "Undeliverable") {
				t.Errorf("filter = %q", r.URL.Query().Get("$filter"))
			}
			writeJSON(w, map[string]any{"value": []map[string]any{{"id": "ndr1", "parentFolderId": "inboxid", "subject": "Undeliverable: hi", "receivedDateTime": "2026-11-25T12:05:00Z"}}})
		case strings.HasSuffix(p, "/translateExchangeIds"):
			writeJSON(w, map[string]any{"value": []map[string]any{{"sourceId": "plain1", "targetId": "plain1"}}})
		case strings.HasSuffix(p, "/$value"):
			parts := strings.Split(p, "/")
			b, ok := bodies[parts[len(parts)-2]]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write([]byte(b))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()
	g := graphapi.New(nil)
	g.BaseURL = ts.URL + "/v1.0"
	c := graph.New(g)

	sent := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	got, err := c.FindBounces(context.Background(), sent, []string{sentID, "<other@example.com>"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].MessageID != sentID || got[0].State != bounce.StateBounced || got[0].Status == "" || got[0].Recipient == "" {
		t.Fatalf("got %+v, want one bounce for %s", got, sentID)
	}
	// A notice from before the send proves nothing.
	if got, err := c.FindBounces(context.Background(), sent.Add(time.Hour), []string{sentID}); err != nil || len(got) != 0 {
		t.Fatalf("notice before send = %+v, %v", got, err)
	}
	if got, err := c.FindBounces(context.Background(), sent, nil); err != nil || got != nil {
		t.Fatalf("no ids = %+v, %v", got, err)
	}
}

// TestGraphFindBouncesSearchShape pins the candidate searches: sender searches
// carry no required text term, and the window opens SendSkew before the send.
func TestGraphFindBouncesSearchShape(t *testing.T) {
	var searches, filters []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case strings.HasSuffix(p, "/mailFolders/inbox"):
			writeJSON(w, map[string]any{"id": "inboxid"})
		case strings.HasSuffix(p, "/inbox/messages"):
			if s := r.URL.Query().Get("$search"); s != "" {
				searches = append(searches, s)
			} else {
				filters = append(filters, r.URL.Query().Get("$filter"))
			}
			writeJSON(w, map[string]any{"value": []map[string]any{}})
		default:
			writeJSON(w, map[string]any{"id": "other"})
		}
	}))
	defer ts.Close()
	g := graphapi.New(nil)
	g.BaseURL = ts.URL + "/v1.0"
	sent := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	if _, err := graph.New(g).FindBounces(context.Background(), sent, []string{"<a@example.com>"}); err != nil {
		t.Fatal(err)
	}
	if len(searches) != 2 {
		t.Fatalf("searches = %q, want two sender searches", searches)
	}
	for _, s := range searches {
		if strings.Contains(s, "delivery") || !strings.Contains(s, "from:") {
			t.Errorf("search %q must be sender-only", s)
		}
	}
	if len(filters) != 1 || !strings.Contains(filters[0], "2026-11-25T11:58:00Z") {
		t.Errorf("filters = %q, want window from 11:58:00Z", filters)
	}
}

// A sender search whose first page has no usable hit, but a next page, must
// still be followed: the notice on page two is found.
func TestGraphFindBouncesFollowsSenderSearchCursor(t *testing.T) {
	notice, err := os.ReadFile("../bounce/testdata/exchange_ndr.eml")
	if err != nil {
		t.Fatal(err)
	}
	const sentID = "<7f3a9c21d04e4b58a1c2@example.com>"
	var pages int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case strings.HasSuffix(p, "/mailFolders/inbox"):
			writeJSON(w, map[string]any{"id": "inboxid"})
		case strings.HasSuffix(p, "/mailFolders/inbox/messages"):
			if r.URL.Query().Get("$search") == "" {
				writeJSON(w, map[string]any{"value": []map[string]any{}})
				return
			}
			if r.URL.Query().Get("$skiptoken") == "" {
				pages++
				writeJSON(w, map[string]any{"value": []map[string]any{}, "@odata.nextLink": "http://x/v1.0/me/mailFolders/inbox/messages?$skiptoken=p2"})
				return
			}
			writeJSON(w, map[string]any{"value": []map[string]any{{"id": "ndr1", "parentFolderId": "inboxid", "subject": "notice", "receivedDateTime": "2026-11-25T12:05:00Z"}}})
		case strings.HasSuffix(p, "/translateExchangeIds"):
			writeJSON(w, map[string]any{"value": []map[string]any{{"sourceId": "ndr1", "targetId": "ndr1"}}})
		case strings.HasSuffix(p, "/$value"):
			_, _ = w.Write(notice)
		default:
			writeJSON(w, map[string]any{"id": "other"})
		}
	}))
	defer ts.Close()
	g := graphapi.New(nil)
	g.BaseURL = ts.URL + "/v1.0"
	got, err := graph.New(g).FindBounces(context.Background(), time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC), []string{sentID})
	if err != nil || len(got) != 1 || got[0].State != bounce.StateBounced {
		t.Fatalf("got %+v, %v; the notice on the second page must be found", got, err)
	}
	if pages == 0 {
		t.Error("the first sender-search page was never requested")
	}
}

// A notice that quotes a whole original is far larger than a draft may be; it
// must still be read and judged.
func TestGraphFindBouncesReadsNoticeLargerThanADraft(t *testing.T) {
	notice, err := os.ReadFile("../bounce/testdata/exchange_ndr.eml")
	if err != nil {
		t.Fatal(err)
	}
	// Pad the notice's text part so it passes the draft limit but stays a notice.
	notice = append(notice, []byte("\r\n"+strings.Repeat("x", provider.MaxDraftRaw+1024))...)
	const sentID = "<7f3a9c21d04e4b58a1c2@example.com>"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case strings.HasSuffix(p, "/mailFolders/inbox"):
			writeJSON(w, map[string]any{"id": "inboxid"})
		case strings.HasSuffix(p, "/mailFolders/inbox/messages"):
			if r.URL.Query().Get("$search") != "" {
				writeJSON(w, map[string]any{"value": []map[string]any{}})
				return
			}
			writeJSON(w, map[string]any{"value": []map[string]any{{"id": "ndr1", "parentFolderId": "inboxid", "subject": "Undeliverable: hi", "receivedDateTime": "2026-11-25T12:05:00Z"}}})
		case strings.HasSuffix(p, "/$value"):
			_, _ = w.Write(notice)
		default:
			writeJSON(w, map[string]any{"id": "other"})
		}
	}))
	defer ts.Close()
	g := graphapi.New(nil)
	g.BaseURL = ts.URL + "/v1.0"
	got, err := graph.New(g).FindBounces(context.Background(), time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC), []string{sentID})
	if err != nil || len(got) != 1 || got[0].State != bounce.StateBounced {
		t.Fatalf("got %+v, %v; a %d byte notice must be judged", got, err, len(notice))
	}
}
