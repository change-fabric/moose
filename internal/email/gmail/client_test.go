package gmail_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"google.golang.org/api/option"

	"github.com/change-fabric/moose/internal/email/bounce"
	"github.com/change-fabric/moose/internal/email/gmail"
	"github.com/change-fabric/moose/internal/email/provider"
)

func b64(s string) string { return base64.URLEncoding.EncodeToString([]byte(s)) }

func newClient(t *testing.T, h http.Handler) *gmail.Client {
	t.Helper()
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	c, err := gmail.New(context.Background(), option.WithEndpoint(ts.URL), option.WithoutAuthentication(), option.WithHTTPClient(ts.Client()))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// A search reads headers only, so has_attachments comes from the filter
// or a multipart/mixed payload, not from counted parts (#143).
func TestSearchMarksHitsWithAttachments(t *testing.T) {
	c := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/gmail/v1/users/me/messages":
			writeJSON(w, map[string]any{"messages": []map[string]string{{"id": "mixed"}, {"id": "plain"}, {"id": "signed"}, {"id": "textonly"}}})
		case "/gmail/v1/users/me/messages/signed":
			writeJSON(w, map[string]any{"id": "signed", "payload": map[string]any{"mimeType": "multipart/signed", "parts": []map[string]any{
				{"mimeType": "multipart/mixed", "parts": []map[string]any{
					{"mimeType": "text/plain"},
					{"mimeType": "application/pdf", "filename": "a.pdf", "body": map[string]any{"attachmentId": "x"}},
				}},
				{"mimeType": "application/pkcs7-signature", "filename": "smime.p7s"},
			}}})
		case "/gmail/v1/users/me/messages/textonly":
			writeJSON(w, map[string]any{"id": "textonly", "payload": map[string]any{"mimeType": "multipart/mixed", "parts": []map[string]any{
				{"mimeType": "text/plain"}, {"mimeType": "text/html"},
			}}})
		case "/gmail/v1/users/me/messages/mixed":
			writeJSON(w, map[string]any{"id": "mixed", "payload": map[string]any{"mimeType": "multipart/mixed"}})
		case "/gmail/v1/users/me/messages/plain":
			writeJSON(w, map[string]any{"id": "plain", "payload": map[string]any{"mimeType": "text/plain"}})
		default:
			http.NotFound(w, r)
		}
	}))
	res, err := c.Search(context.Background(), provider.Query{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, m := range res.Messages {
		got[m.ID] = m.HasAttachments
	}
	want := map[string]bool{"mixed": true, "plain": false, "signed": true, "textonly": false}
	for id, w := range want {
		if got[id] != w {
			t.Errorf("unfiltered %s: has_attachments=%v, want %v", id, got[id], w)
		}
	}
	res, err = c.Search(context.Background(), provider.Query{HasAttachment: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range res.Messages {
		if !m.HasAttachments {
			t.Errorf("has_attachment search hit %s not marked", m.ID)
		}
	}
}

func TestSearchSendsCompiledQueryAndCursor(t *testing.T) {
	var gotQ, gotToken, gotMax string
	c := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/gmail/v1/users/me/messages":
			gotQ, gotToken, gotMax = r.URL.Query().Get("q"), r.URL.Query().Get("pageToken"), r.URL.Query().Get("maxResults")
			writeJSON(w, map[string]any{"messages": []map[string]string{{"id": "m1"}}, "nextPageToken": "next"})
		case r.URL.Path == "/gmail/v1/users/me/messages/m1":
			writeJSON(w, map[string]any{
				"id": "m1", "threadId": "t1", "labelIds": []string{"INBOX", "UNREAD"}, "internalDate": "1767323045000",
				"payload": map[string]any{"headers": []map[string]string{
					{"name": "From", "value": "Bob <bob@example.com>"},
					{"name": "To", "value": "me@example.com, Al <al@example.com>"},
					{"name": "Subject", "value": "hello"},
				}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	res, err := c.Search(context.Background(), provider.Query{From: "bob@example.com", Unread: true, Limit: 7, Cursor: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	if gotQ != `from:"bob@example.com" is:unread` || gotToken != "tok" || gotMax != "7" {
		t.Errorf("request q=%q token=%q max=%q", gotQ, gotToken, gotMax)
	}
	if res.NextCursor != "next" || len(res.Messages) != 1 {
		t.Fatalf("result %+v", res)
	}
	m := res.Messages[0]
	if m.From.Email != "bob@example.com" || m.From.Name != "Bob" || len(m.To) != 2 || m.Subject != "hello" || !m.Unread || m.ThreadID != "t1" {
		t.Errorf("message %+v", m)
	}
}

func TestGetMessageBodyAndAttachments(t *testing.T) {
	c := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"id": "m1", "payload": map[string]any{
			"mimeType": "multipart/mixed",
			"parts": []map[string]any{
				{"mimeType": "text/plain", "body": map[string]any{"data": b64("hi there")}},
				{"mimeType": "text/html", "body": map[string]any{"data": b64("<b>hi</b>")}},
				{"partId": "2", "mimeType": "application/pdf", "filename": "a.pdf", "body": map[string]any{"attachmentId": "att1", "size": 12}},
			},
		}})
	}))
	m, err := c.GetMessage(context.Background(), "m1")
	if err != nil {
		t.Fatal(err)
	}
	if m.BodyText != "hi there" || m.BodyHTML != "<b>hi</b>" {
		t.Errorf("body %q html %q", m.BodyText, m.BodyHTML)
	}
	if len(m.Attachments) != 1 || m.Attachments[0].ID != "2" || m.Attachments[0].Filename != "a.pdf" {
		t.Errorf("attachments %+v", m.Attachments)
	}
}

// Two files share a name and one is nested, so only the part id tells them apart.
func TestOpenAttachment(t *testing.T) {
	pdf := func(part, att string) map[string]any {
		return map[string]any{"partId": part, "mimeType": "application/pdf", "filename": "a.pdf", "body": map[string]any{"attachmentId": att, "size": 9}}
	}
	payloads := map[string]any{
		"multi": map[string]any{"mimeType": "multipart/mixed", "parts": []map[string]any{
			{"partId": "0", "mimeType": "multipart/mixed", "parts": []map[string]any{pdf("0.1", "nested")}},
			pdf("1", "top"),
		}},
		"single": pdf("", "only"),
	}
	c := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, att, ok := strings.Cut(r.URL.Path, "/attachments/"); ok {
			writeJSON(w, map[string]any{"data": b64("bytes of " + att)})
			return
		}
		id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		writeJSON(w, map[string]any{"id": id, "payload": payloads[id]})
	}))
	for _, tc := range []struct{ message, attachment, want string }{
		{"multi", "0.1", "bytes of nested"},
		{"multi", "1", "bytes of top"},
		{"single", "root", "bytes of only"},
	} {
		rc, meta, err := c.OpenAttachment(context.Background(), tc.message, tc.attachment)
		if err != nil {
			t.Fatalf("%s %s: %v", tc.message, tc.attachment, err)
		}
		b, _ := io.ReadAll(rc)
		rc.Close()
		if string(b) != tc.want || meta.ID != tc.attachment || meta.Filename != "a.pdf" {
			t.Errorf("%s %s: got %q %+v", tc.message, tc.attachment, b, meta)
		}
	}
	for _, id := range []string{"nope", "0", ""} {
		if _, _, err := c.OpenAttachment(context.Background(), "multi", id); !errors.Is(err, provider.ErrNotFound) {
			t.Errorf("attachment %q err = %v, want ErrNotFound", id, err)
		}
	}
}

func TestDraftAndSendCarryExactBytes(t *testing.T) {
	raw := "From: me@example.com\r\nTo: a@example.com\r\nSubject: s\r\n\r\nbody é\r\n"
	var sent, drafted string
	c := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Raw     string `json:"raw"`
			Message struct {
				Raw string `json:"raw"`
			} `json:"message"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch {
		case strings.HasSuffix(r.URL.Path, "/messages/send"):
			sent = body.Raw
			writeJSON(w, map[string]any{"id": "sent1", "threadId": "t9"})
		case strings.HasSuffix(r.URL.Path, "/drafts") && r.Method == http.MethodPost:
			drafted = body.Message.Raw
			writeJSON(w, map[string]any{"id": "d1", "message": map[string]any{"id": "dm1", "threadId": "t9"}})
		case strings.HasSuffix(r.URL.Path, "/drafts/d1") && r.Method == http.MethodGet:
			writeJSON(w, map[string]any{"id": "d1", "message": map[string]any{"raw": b64(raw)}})
		default:
			http.NotFound(w, r)
		}
	}))
	ctx := context.Background()
	d, err := c.CreateDraft(ctx, provider.DraftInput{Raw: []byte(raw), ThreadID: "t9"})
	if err != nil || d.ID != "d1" || d.MessageID != "dm1" {
		t.Fatalf("create %+v %v", d, err)
	}
	got, err := c.GetDraftRaw(ctx, "d1")
	if err != nil || string(got) != raw {
		t.Fatalf("raw %q %v", got, err)
	}
	sm, err := c.SendDraft(ctx, []byte(raw), "t9")
	if err != nil || sm.MessageID != "sent1" {
		t.Fatalf("send %+v %v", sm, err)
	}
	for name, v := range map[string]string{"draft": drafted, "send": sent} {
		if b, err := base64.URLEncoding.DecodeString(v); err != nil || string(b) != raw {
			t.Errorf("%s bytes differ: %q %v", name, b, err)
		}
	}
}

func TestErrorsMapToSentinels(t *testing.T) {
	for status, want := range map[int]error{404: provider.ErrNotFound, 401: provider.ErrAuth, 400: provider.ErrInvalidQuery, 429: provider.ErrRateLimited, 502: provider.ErrUnavailable} {
		c := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"error":{"message":"x"}}`))
		}))
		if _, err := c.GetMessage(context.Background(), "m"); !errors.Is(err, want) {
			t.Errorf("status %d: err = %v, want %v", status, err, want)
		}
	}
}

// Only a 5xx is worth a retry; an answer that is neither 4xx nor 5xx is not one.
func TestAnUnexpectedStatusIsNotAServerError(t *testing.T) {
	c := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNotModified) }))
	if _, err := c.GetMessage(context.Background(), "m"); err == nil || errors.Is(err, provider.ErrUnavailable) {
		t.Errorf("err = %v, want an error that is not ErrUnavailable", err)
	}
}

func TestListMailboxes(t *testing.T) {
	c := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"labels": []map[string]string{{"id": "INBOX", "name": "INBOX", "type": "system"}, {"id": "Label_1", "name": "Acme", "type": "user"}}})
	}))
	mb, err := c.ListMailboxes(context.Background())
	if err != nil || len(mb) != 2 || !mb[0].System || mb[1].System || mb[1].Name != "Acme" {
		t.Fatalf("%+v %v", mb, err)
	}
	if got := c.Capabilities(); got.SearchDialect != provider.DialectGmail || !got.Threads || got.NativeDraftSend {
		t.Errorf("capabilities %+v", got)
	}
}

func TestProfileReadsAddressAndSenderName(t *testing.T) {
	c := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/gmail/v1/users/me/profile":
			writeJSON(w, map[string]any{"emailAddress": "Pat@Example.com"})
		case "/gmail/v1/users/me/settings/sendAs":
			writeJSON(w, map[string]any{"sendAs": []map[string]any{
				{"sendAsEmail": "alias@example.com", "displayName": "Alias"},
				{"sendAsEmail": "pat@example.com", "displayName": "Pat Taylor", "isPrimary": true},
			}})
		default:
			http.NotFound(w, r)
		}
	}))
	p, err := c.Profile(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if p.Address != "Pat@Example.com" || p.DisplayName != "Pat Taylor" {
		t.Fatalf("profile = %+v", p)
	}
}

func TestProfileSurvivesSendAsFailureAndMapsAuthErrors(t *testing.T) {
	c := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/gmail/v1/users/me/profile" {
			writeJSON(w, map[string]any{"emailAddress": "pat@example.com"})
			return
		}
		http.Error(w, "forbidden", http.StatusForbidden)
	}))
	p, err := c.Profile(context.Background())
	if err != nil || p.Address != "pat@example.com" || p.DisplayName != "" {
		t.Fatalf("profile = %+v, %v", p, err)
	}
	bad := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusUnauthorized)
	}))
	if _, err := bad.Profile(context.Background()); !errors.Is(err, provider.ErrAuth) {
		t.Fatalf("401 err = %v, want provider.ErrAuth", err)
	}
}

func TestQuotaForbiddenIsRateLimitedButOtherForbiddenIsNot(t *testing.T) {
	for reason, want := range map[string]bool{"rateLimitExceeded": true, "userRateLimitExceeded": true, "insufficientPermissions": false} {
		c := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(403)
			_, _ = w.Write([]byte(`{"error":{"code":403,"message":"x","errors":[{"reason":"` + reason + `","message":"x"}]}}`))
		}))
		_, err := c.GetMessage(context.Background(), "m")
		if errors.Is(err, provider.ErrRateLimited) != want {
			t.Errorf("reason %s: err = %v, rate limited want %v", reason, err, want)
		}
	}
}

// A search fetches metadata one message at a time, so the page size is capped.
func TestSearchCapsMetadataFetchesPerCall(t *testing.T) {
	var gotMax string
	var fetched int
	c := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/gmail/v1/users/me/messages" {
			gotMax = r.URL.Query().Get("maxResults")
			writeJSON(w, map[string]any{"messages": []map[string]string{{"id": "m1"}}})
			return
		}
		fetched++
		writeJSON(w, map[string]any{"id": "m1"})
	}))
	if _, err := c.Search(context.Background(), provider.Query{Limit: 500}); err != nil {
		t.Fatal(err)
	}
	if gotMax != strconv.Itoa(provider.MaxFetch) || provider.MaxFetch != 25 {
		t.Fatalf("maxResults = %q, want %d", gotMax, provider.MaxFetch)
	}
	if fetched != 1 {
		t.Fatalf("fetched %d", fetched)
	}
}

// A draft whose size estimate is over the limit is refused from the metadata
// read alone: its content is never downloaded.
func TestGetDraftRawRefusesAnOversizedDraftWithoutDownloadingIt(t *testing.T) {
	var rawFetches int
	c := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("format") {
		case "minimal":
			writeJSON(w, map[string]any{"id": "d1", "message": map[string]any{"id": "m", "sizeEstimate": provider.MaxDraftRaw + 1}})
		default:
			rawFetches++
			writeJSON(w, map[string]any{"id": "d1", "message": map[string]any{"raw": b64("x")}})
		}
	}))
	if _, err := c.GetDraftRaw(context.Background(), "d1"); !errors.Is(err, provider.ErrDraftTooLarge) {
		t.Fatalf("err = %v, want ErrDraftTooLarge", err)
	}
	if rawFetches != 0 {
		t.Fatalf("the raw content was fetched %d times for an oversized draft", rawFetches)
	}
}

// A draft that lies about its size is still caught after decoding.
func TestGetDraftRawChecksTheDecodedSizeToo(t *testing.T) {
	big := strings.Repeat("y", provider.MaxDraftRaw+1)
	c := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("format") == "minimal" {
			writeJSON(w, map[string]any{"id": "d1", "message": map[string]any{"sizeEstimate": 10}})
			return
		}
		writeJSON(w, map[string]any{"id": "d1", "message": map[string]any{"raw": b64(big)}})
	}))
	if _, err := c.GetDraftRaw(context.Background(), "d1"); !errors.Is(err, provider.ErrDraftTooLarge) {
		t.Fatalf("err = %v, want ErrDraftTooLarge", err)
	}
}

// Gmail prepends a Received trace header to stored drafts; it is dropped so
// the draft passes the sendable-header allowlist. Other headers stay.
func TestGetDraftRawDropsGmailsLeadingReceivedHeader(t *testing.T) {
	stored := "Received: from 1 named unknown\r\n by gmailapi.google.com\r\n with HTTPREST; Fri, 27 Nov 2026 03:00:00 -0800\r\n" +
		"Received: from 2\r\nFrom: a@b.c\r\nTo: d@e.f\r\nX-Other: kept\r\n\r\nbody"
	c := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("format") == "minimal" {
			writeJSON(w, map[string]any{"id": "d1", "message": map[string]any{"sizeEstimate": 10}})
			return
		}
		writeJSON(w, map[string]any{"id": "d1", "message": map[string]any{"raw": b64(stored)}})
	}))
	raw, err := c.GetDraftRaw(context.Background(), "d1")
	if err != nil {
		t.Fatal(err)
	}
	if want := "From: a@b.c\r\nTo: d@e.f\r\nX-Other: kept\r\n\r\nbody"; string(raw) != want {
		t.Fatalf("raw = %q, want %q", raw, want)
	}
}

// Definite client errors on send are ErrRejected, so the send engine can tell
// "not accepted" from a timeout or a server error, which is unknown.
func TestSendClassifiesDefiniteAndAmbiguousFailures(t *testing.T) {
	for status, wantRejected := range map[int]bool{400: false, 403: true, 413: true, 422: true, 500: false, 503: false} {
		c := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"error":{"code":` + strconv.Itoa(status) + `,"message":"x"}}`))
		}))
		_, err := c.SendDraft(context.Background(), []byte("From: a@b.c\r\n\r\nx"), "")
		if got := errors.Is(err, provider.ErrRejected); got != wantRejected {
			t.Errorf("status %d: ErrRejected = %v, want %v (err %v)", status, got, wantRejected, err)
		}
		if status >= 500 && (errors.Is(err, provider.ErrRejected) || errors.Is(err, provider.ErrAuth) || errors.Is(err, provider.ErrNotFound)) {
			t.Errorf("status %d must stay ambiguous: %v", status, err)
		}
	}
}

func TestGetMessageReadsThreadingHeaders(t *testing.T) {
	c := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"id": "m1", "threadId": "t1", "payload": map[string]any{
			"mimeType": "text/plain", "body": map[string]any{"data": b64("hi")},
			"headers": []map[string]string{
				{"name": "From", "value": "a@b.c"}, {"name": "Message-ID", "value": " <abc@mail.example> "}, {"name": "References", "value": "<r1@x> <r2@x>"},
			}}})
	}))
	m, err := c.GetMessage(context.Background(), "m1")
	if err != nil || m.RFCMessageID != "<abc@mail.example>" || m.References != "<r1@x> <r2@x>" {
		t.Fatalf("message = %+v, %v", m, err)
	}
}

// FindBounces lists daemon mail read-only, reads each notice raw and returns a
// verdict only for a message a notice proves bounced.
func TestFindBouncesGmail(t *testing.T) {
	notice, err := os.ReadFile("../bounce/testdata/gmail_dsn.eml")
	if err != nil {
		t.Fatal(err)
	}
	var q string
	c := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("%s %s: a bounce search must be read-only", r.Method, r.URL.Path)
		}
		switch r.URL.Path {
		case "/gmail/v1/users/me/messages":
			q = r.URL.Query().Get("q")
			writeJSON(w, map[string]any{"messages": []map[string]string{{"id": "n1"}}})
		case "/gmail/v1/users/me/messages/n1":
			if f := r.URL.Query().Get("format"); f != "raw" {
				t.Errorf("format = %q", f)
			}
			writeJSON(w, map[string]any{"id": "n1", "raw": b64(string(notice))})
		default:
			http.NotFound(w, r)
		}
	}))
	got, err := c.FindBounces(context.Background(), time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC),
		[]string{"<7f3a9c21d04e4b58a1c2@example.com>", "<other@example.com>"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].MessageID != "<7f3a9c21d04e4b58a1c2@example.com>" || got[0].State != bounce.StateBounced || got[0].Status != "5.1.1" {
		t.Fatalf("got %+v", got)
	}
	if !strings.HasPrefix(q, "from:(mailer-daemon OR postmaster) newer_than:") {
		t.Errorf("q = %q", q)
	}
}

func TestFindBouncesEdges(t *testing.T) {
	ctx := context.Background()
	since := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	ids := []string{"<a@example.com>"}

	c := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("no ids must make no request, got %s", r.URL.Path)
	}))
	if got, err := c.FindBounces(ctx, since, nil); err != nil || got != nil {
		t.Errorf("no ids: %v %v", got, err)
	}

	c = newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "boom", http.StatusInternalServerError) }))
	if _, err := c.FindBounces(ctx, since, ids); err == nil {
		t.Error("a failed list must be an error")
	}

	c = newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/gmail/v1/users/me/messages" {
			writeJSON(w, map[string]any{"messages": []map[string]string{{"id": "n1"}, {"id": "n2"}}})
			return
		}
		if strings.HasSuffix(r.URL.Path, "/n1") {
			writeJSON(w, map[string]any{"id": "n1", "raw": "!!not base64!!"})
			return
		}
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	if _, err := c.FindBounces(ctx, since, ids); err == nil {
		t.Error("a failed read must be an error")
	}
}

// A delay notice for an id must not hide a permanent failure for the same id.
func TestFindBouncesBouncedSupersedesDelayed(t *testing.T) {
	delayed, err := os.ReadFile("../bounce/testdata/delayed_4xx.eml")
	if err != nil {
		t.Fatal(err)
	}
	failed, err := os.ReadFile("../bounce/testdata/gmail_dsn.eml")
	if err != nil {
		t.Fatal(err)
	}
	c := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/gmail/v1/users/me/messages":
			writeJSON(w, map[string]any{"messages": []map[string]string{{"id": "n1"}, {"id": "n2"}}})
		case "/gmail/v1/users/me/messages/n1":
			writeJSON(w, map[string]any{"id": "n1", "raw": b64(string(delayed))})
		case "/gmail/v1/users/me/messages/n2":
			writeJSON(w, map[string]any{"id": "n2", "raw": b64(string(failed))})
		default:
			http.NotFound(w, r)
		}
	}))
	got, err := c.FindBounces(context.Background(), time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC),
		[]string{"<7f3a9c21d04e4b58a1c2@example.com>"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].State != bounce.StateBounced {
		t.Fatalf("got %+v", got)
	}
}

// A matching notice on a later page of daemon mail is still found.
func TestFindBouncesFollowsPages(t *testing.T) {
	failed, err := os.ReadFile("../bounce/testdata/gmail_dsn.eml")
	if err != nil {
		t.Fatal(err)
	}
	c := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/gmail/v1/users/me/messages":
			if r.URL.Query().Get("pageToken") == "p2" {
				writeJSON(w, map[string]any{"messages": []map[string]string{{"id": "n2"}}})
				return
			}
			writeJSON(w, map[string]any{"messages": []map[string]string{{"id": "n1"}}, "nextPageToken": "p2"})
		case "/gmail/v1/users/me/messages/n1":
			writeJSON(w, map[string]any{"id": "n1", "raw": b64("Subject: unrelated\r\n\r\nhi")})
		case "/gmail/v1/users/me/messages/n2":
			writeJSON(w, map[string]any{"id": "n2", "raw": b64(string(failed))})
		default:
			http.NotFound(w, r)
		}
	}))
	got, err := c.FindBounces(context.Background(), time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC),
		[]string{"<7f3a9c21d04e4b58a1c2@example.com>"})
	if err != nil || len(got) != 1 || got[0].State != bounce.StateBounced {
		t.Fatalf("got %+v, %v", got, err)
	}
}

// Once every id is proven bounced, a later unrelated notice that fails to read
// must not erase the verdict.
func TestFindBouncesStopsOnceAllFound(t *testing.T) {
	notice, err := os.ReadFile("../bounce/testdata/gmail_dsn.eml")
	if err != nil {
		t.Fatal(err)
	}
	c := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/gmail/v1/users/me/messages":
			writeJSON(w, map[string]any{"messages": []map[string]string{{"id": "n1"}, {"id": "n2"}}})
		case strings.HasSuffix(r.URL.Path, "/n1"):
			writeJSON(w, map[string]any{"id": "n1", "raw": b64(string(notice))})
		default:
			t.Errorf("fetched %s after every id was proven", r.URL.Path)
			http.Error(w, "gone", http.StatusNotFound)
		}
	}))
	got, err := c.FindBounces(context.Background(), time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC),
		[]string{"<7f3a9c21d04e4b58a1c2@example.com>"})
	if err != nil || len(got) != 1 || got[0].State != bounce.StateBounced {
		t.Fatalf("got %+v, %v", got, err)
	}
}

// Only Google's "Mail service not enabled" says the account has no Gmail; its
// other failed preconditions stay an ordinary bad request.
func TestProfileTellsAnAccountWithNoGmail(t *testing.T) {
	for msg, want := range map[string]bool{"Mail service not enabled": true, "Precondition check failed.": false} {
		c := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"code":400,"message":"` + msg + `","status":"FAILED_PRECONDITION","errors":[{"reason":"failedPrecondition","message":"` + msg + `"}]}}`))
		}))
		if _, err := c.Profile(context.Background()); errors.Is(err, provider.ErrNoMailbox) != want {
			t.Errorf("%q: err = %v, no mailbox = %v, want %v", msg, err, !want, want)
		}
	}
}
