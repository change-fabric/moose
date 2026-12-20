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
