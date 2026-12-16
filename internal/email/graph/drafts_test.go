package graph_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/email/graph"
	"github.com/change-fabric/moose/internal/email/mailmsg"
	"github.com/change-fabric/moose/internal/email/provider"
	"github.com/change-fabric/moose/internal/email/provider/providertest"
	"github.com/change-fabric/moose/internal/graphapi"
)

func approved(t *testing.T) []byte {
	t.Helper()
	raw, err := mailmsg.Build(mailmsg.Message{
		From: "Me <me@example.com>", To: []string{"you@example.com"}, Cc: []string{"cc@example.com"}, Bcc: []string{"bcc@example.com"},
		Subject: "Quarterly plan", Body: "Line one\n\nLine two\n",
	}, time.Date(2026, 3, 4, 10, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestCreateDraftPostsJSONAndReturnsTheImmutableID(t *testing.T) {
	c, s := newGraph(t)
	d, err := c.CreateDraft(context.Background(), provider.DraftInput{Raw: approved(t)})
	if err != nil {
		t.Fatal(err)
	}
	if d.ID == "" || d.MessageID == "" || d.ThreadID == "" {
		t.Fatalf("draft = %+v", d)
	}
	reqs := s.Requests()
	if len(reqs) != 1 || reqs[0] != "POST /v1.0/me/messages" {
		t.Fatalf("requests = %v, want one POST /me/messages (the stub rejects a request without the ImmutableId Prefer header)", reqs)
	}
}

func TestDraftSnapshotIsAMailmsgRebuildWithPinnedDateAndNoMessageID(t *testing.T) {
	c, s := newGraph(t)
	d, err := c.CreateDraft(context.Background(), provider.DraftInput{Raw: approved(t)})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := c.GetDraftRaw(context.Background(), d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(bytes.ToLower(raw), []byte("message-id:")) {
		t.Errorf("the canonical rebuild must not carry a Message-ID:\n%s", raw)
	}
	if bytes.Contains(raw, []byte("X-MS-")) || bytes.Contains(raw, []byte("Thread-Index")) {
		t.Errorf("Exchange headers must not leak into the snapshot:\n%s", raw)
	}
	// Date is lastModifiedDateTime, so it moves with an edit and with nothing else.
	want, err := mailmsg.Build(mailmsg.Message{
		From: "Me <me@example.com>", To: []string{"you@example.com"}, Cc: []string{"cc@example.com"}, Bcc: []string{"bcc@example.com"},
		Subject: "Quarterly plan", Body: "Line one\n\nLine two\n",
	}, s.msg(d.ID).modifiedAt())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, want) {
		t.Errorf("snapshot differs from the mailmsg.Build of the draft's fields\nwant %q\n got %q", want, raw)
	}
	p, err := mailmsg.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(p.Recipients(), ","); got != "bcc@example.com,cc@example.com,you@example.com" {
		t.Errorf("recipients = %s", got)
	}
}

func TestUpdateDraftPatchesAndKeepsTheID(t *testing.T) {
	c, s := newGraph(t)
	ctx := context.Background()
	d, err := c.CreateDraft(ctx, provider.DraftInput{Raw: approved(t)})
	if err != nil {
		t.Fatal(err)
	}
	before, _ := c.GetDraftRaw(ctx, d.ID)
	next, err := mailmsg.Build(mailmsg.Message{From: "me@example.com", To: []string{"new@example.com"}, Subject: "Changed", Body: "new"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	up, err := c.UpdateDraft(ctx, d.ID, provider.DraftInput{Raw: next})
	if err != nil || up.ID != d.ID {
		t.Fatalf("update = %+v, %v", up, err)
	}
	after, _ := c.GetDraftRaw(ctx, d.ID)
	if bytes.Equal(before, after) {
		t.Fatal("the PATCH did not change the draft")
	}
	var patched bool
	for _, r := range s.Requests() {
		patched = patched || strings.HasPrefix(r, "PATCH /v1.0/me/messages/")
	}
	if !patched {
		t.Errorf("no PATCH in %v", s.Requests())
	}
	// A PATCH replaces content: the old Cc and Bcc must be gone.
	p, _ := mailmsg.Parse(after)
	if len(p.Cc) != 0 || len(p.Bcc) != 0 || len(p.To) != 1 {
		t.Errorf("update merged instead of replacing: %+v", p)
	}
}

func TestDeleteDraftUsesPermanentDeleteAndNeverTouchesANonDraft(t *testing.T) {
	c, s := newGraph(t)
	ctx := context.Background()
	d, err := c.CreateDraft(ctx, provider.DraftInput{Raw: approved(t)})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteDraft(ctx, d.ID); err != nil {
		t.Fatal(err)
	}
	var perm bool
	for _, r := range s.Requests() {
		perm = perm || strings.HasSuffix(r, "/permanentDelete")
	}
	if !perm {
		t.Errorf("no permanentDelete in %v", s.Requests())
	}
	inbox := seed(t, s, provider.MailboxInbox, "Received", "hello", time.Now(), true)
	n := len(s.Requests())
	if err := c.DeleteDraft(ctx, inbox.ID); !errors.Is(err, provider.ErrNotFound) {
		t.Fatalf("DeleteDraft of a received message err = %v, want ErrNotFound", err)
	}
	if _, err := c.UpdateDraft(ctx, inbox.ID, provider.DraftInput{Raw: approved(t)}); !errors.Is(err, provider.ErrNotFound) {
		t.Fatalf("UpdateDraft of a received message err = %v, want ErrNotFound", err)
	}
	if _, err := c.GetDraftRaw(ctx, inbox.ID); !errors.Is(err, provider.ErrNotFound) {
		t.Fatalf("GetDraftRaw of a received message err = %v, want ErrNotFound", err)
	}
	for _, r := range s.Requests()[n:] {
		if !strings.HasPrefix(r, "GET ") {
			t.Errorf("a non-draft id caused a write: %s", r)
		}
	}
	if s.msg(inbox.ID) == nil {
		t.Fatal("the received message was deleted")
	}
}

func TestStageIssueAndLookupSentCorrelateByTheStagingID(t *testing.T) {
	c, s := newGraph(t)
	ctx := context.Background()
	st, err := c.StageDraft(ctx, approved(t))
	if err != nil || st.ID == "" || st.InternetMessageID == "" {
		t.Fatalf("staged = %+v, %v", st, err)
	}
	cp, err := c.LookupSent(ctx, st.ID)
	if err != nil || cp.State != provider.SentPending {
		t.Fatalf("before the send: %+v, %v; a draft still visible is pending, never a failure", cp, err)
	}
	if err := c.IssueSend(ctx, st.ID); err != nil {
		t.Fatal(err)
	}
	cp, err = c.LookupSent(ctx, st.ID)
	if err != nil || cp.State != provider.SentFound || cp.ID != st.ID || cp.InternetMessageID != st.InternetMessageID || len(cp.Raw) == 0 {
		t.Fatalf("after the send: %+v, %v", cp, err)
	}
	want, _ := mailmsg.Parse(approved(t))
	got, err := mailmsg.Parse(cp.Raw)
	if err != nil {
		t.Fatal(err)
	}
	if diff := mailmsg.SemanticDiff(want, got); diff != "" {
		t.Errorf("sent copy differs: %s", diff)
	}
	if _, err := c.LookupSent(ctx, "AAMkNoSuch="); err != nil {
		t.Errorf("a missing id is SentMissing, not an error: %v", err)
	} else if cp, _ := c.LookupSent(ctx, "AAMkNoSuch="); cp.State != provider.SentMissing {
		t.Errorf("state = %v, want SentMissing", cp.State)
	}
	// Two identical messages sent back to back correlate independently.
	a, _ := c.StageDraft(ctx, approved(t))
	b, _ := c.StageDraft(ctx, approved(t))
	if a.ID == b.ID {
		t.Fatal("two staging drafts share an id")
	}
	if err := c.IssueSend(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	if ca, _ := c.LookupSent(ctx, a.ID); ca.State != provider.SentPending {
		t.Errorf("the unsent twin reads %v, want pending", ca.State)
	}
	if cb, _ := c.LookupSent(ctx, b.ID); cb.State != provider.SentFound || cb.ID != b.ID {
		t.Errorf("the sent twin reads %+v", cb)
	}
	_ = s
}

func TestDeleteStagingNeverDeletesTheSentCopy(t *testing.T) {
	c, s := newGraph(t)
	ctx := context.Background()
	st, _ := c.StageDraft(ctx, approved(t))
	if err := c.IssueSend(ctx, st.ID); err != nil {
		t.Fatal(err)
	}
	n := len(s.Requests())
	if err := c.DeleteStaging(ctx, st.ID); !errors.Is(err, provider.ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound for a message that has moved to Sent Items", err)
	}
	if s.msg(st.ID) == nil {
		t.Fatal("the Sent Items copy was deleted")
	}
	for _, r := range s.Requests()[n:] {
		if strings.Contains(r, "permanentDelete") {
			t.Errorf("permanentDelete was issued for a sent message: %s", r)
		}
	}
	// A staging draft that was never sent is deleted.
	un, _ := c.StageDraft(ctx, approved(t))
	if err := c.DeleteStaging(ctx, un.ID); err != nil {
		t.Fatal(err)
	}
	if s.msg(un.ID) != nil {
		t.Fatal("the unsent staging draft is still there")
	}
}

// Only the enumerated answers prove a rejection; every other answer to a send
// leaves the outcome unknown.
func TestOnlyEnumeratedAnswersProveASendWasRejected(t *testing.T) {
	cases := []struct {
		status   int
		code     string
		rejected bool
	}{
		{400, "ErrorInvalidRecipients", true},
		{400, "ErrorInvalidRequest", true},
		{403, "ErrorAccessDenied", true},
		{403, "ErrorSendAsDenied", true},
		{403, "ErrorSubmissionQuotaExceeded", true},
		{413, "ErrorMessageSizeExceeded", true},
		{422, "ErrorQuotaExceeded", true},
		{400, "ErrorSomethingElse", false},
		{403, "ErrorItemNotFound", false},
		{404, "ErrorItemNotFound", false},
		{401, "InvalidAuthenticationToken", false},
		{429, "ApplicationThrottled", false},
		{500, "ErrorInternalServerError", false},
		{503, "ErrorServerBusy", false},
		{504, "ErrorTimeout", false},
		{422, "ErrorSomethingElse", false},
	}
	for _, tc := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(`{"error":{"code":"` + tc.code + `","message":"x"}}`))
		}))
		g := graphapi.New(nil)
		g.BaseURL = srv.URL
		err := graph.New(g).IssueSend(context.Background(), "AAMkStage=")
		srv.Close()
		if err == nil {
			t.Fatalf("%d %s: no error", tc.status, tc.code)
		}
		if got := errors.Is(err, provider.ErrSendRejected); got != tc.rejected {
			t.Errorf("%d %s: ErrSendRejected = %v, want %v (err %v)", tc.status, tc.code, got, tc.rejected, err)
		}
		if tc.rejected && !errors.Is(err, provider.ErrRejected) {
			t.Errorf("%d %s: a proven rejection must also be ErrRejected", tc.status, tc.code)
		}
	}
}

func TestAHTMLOrAttachmentDraftIsNotSendableAsText(t *testing.T) {
	c, s := newGraph(t)
	ctx := context.Background()
	d, err := c.CreateDraft(ctx, provider.DraftInput{Raw: approved(t)})
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.find(d.ID).hasAtt = true
	s.mu.Unlock()
	_, err = c.GetDraftRaw(ctx, d.ID)
	if !mailmsg.IsProblem(err) {
		t.Fatalf("a draft with an attachment err = %v, want a mailmsg.Problem", err)
	}
	s.mu.Lock()
	m := s.find(d.ID)
	m.hasAtt, m.htmlBody = false, true
	s.mu.Unlock()
	if _, err = c.GetDraftRaw(ctx, d.ID); err != nil {
		t.Fatalf("an HTML draft Graph converts to text on request err = %v, want none", err)
	}
	s.mu.Lock()
	s.ignoreBodyPref = true
	s.mu.Unlock()
	if _, err = c.GetDraftRaw(ctx, d.ID); !mailmsg.IsProblem(err) {
		t.Fatalf("a draft whose body Graph returns as HTML err = %v, want a mailmsg.Problem", err)
	}
}

func TestGraphRefusesMultipart(t *testing.T) {
	c, _ := newGraph(t)
	raw, err := mailmsg.Build(mailmsg.Message{From: "me@example.com", To: []string{"a@example.com"}, Subject: "s", Body: "t", HTML: "<p>t</p>",
		Attachments: []mailmsg.Attachment{{Name: "a.txt", MIME: "text/plain", Bytes: []byte("x")}}}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.CreateDraft(context.Background(), provider.DraftInput{Raw: raw}); !mailmsg.IsProblem(err) {
		t.Fatalf("CreateDraft of a multipart message err = %v, want a mailmsg.Problem", err)
	}
}

func TestGraphRefusesHTMLDrafts(t *testing.T) {
	c, s := newGraph(t)
	raw, err := mailmsg.Build(mailmsg.Message{From: "me@example.com", To: []string{"you@example.com"}, Subject: "s", Body: "hi", HTML: "<p>hi</p>"},
		time.Date(2026, 3, 4, 10, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.CreateDraft(context.Background(), provider.DraftInput{Raw: raw}); !mailmsg.IsProblem(err) {
		t.Fatalf("err = %v, want a mailmsg problem", err)
	}
	if n := len(s.Requests()); n != 0 {
		t.Errorf("%d requests reached Graph for an HTML draft", n)
	}
}

// reply builds the approved bytes of a reply to orig, as email_create_draft
// does: In-Reply-To and References name the original's Message-ID.
func reply(t *testing.T, origMsgID string) []byte {
	t.Helper()
	raw, err := mailmsg.Build(mailmsg.Message{
		From: "Me <me@example.com>", To: []string{"you@example.com"}, Cc: []string{"cc@example.com"},
		Subject: "Re: Quarterly plan", Body: "Sounds good.\n", InReplyTo: origMsgID, References: origMsgID,
	}, time.Date(2026, 3, 4, 10, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// Graph cannot set In-Reply-To on a created draft, so a reply is made with
// createReply on the original (which joins its conversation) and then patched
// to carry exactly the fields moose was given.
func TestCreateDraftReplyUsesCreateReplyAndJoinsTheConversation(t *testing.T) {
	c, s := newGraph(t)
	ctx := context.Background()
	orig := s.SeedMessage(t, providertest.SeedMessage{Mailbox: provider.MailboxInbox, ThreadKey: "plan",
		From: provider.Address{Email: "bob@example.com"}, To: []provider.Address{{Email: "me@example.com"}},
		Subject: "Quarterly plan", Body: "the original", Date: time.Now()})
	d, err := c.CreateDraft(ctx, provider.DraftInput{Raw: reply(t, "<"+orig.ID+"@example.com>"), ThreadID: orig.ThreadID})
	if err != nil {
		t.Fatal(err)
	}
	if d.ThreadID != orig.ThreadID {
		t.Errorf("reply thread = %q, want the original's %q", d.ThreadID, orig.ThreadID)
	}
	var created, patched bool
	for _, r := range s.Requests() {
		if r == "POST /v1.0/me/messages" {
			t.Errorf("a reply must not be created with a plain POST /me/messages: %v", s.Requests())
		}
		created = created || r == "POST /v1.0/me/messages/"+orig.ID+"/createReply"
		patched = patched || (created && r == "PATCH /v1.0/me/messages/"+d.ID)
	}
	if !created || !patched {
		t.Fatalf("requests = %v, want createReply on %s then a PATCH of the new draft", s.Requests(), orig.ID)
	}
	// createReply itself carries moose's fields, so Graph never holds a draft
	// with only the quoted original.
	s.mu.Lock()
	in := s.replyIn
	s.mu.Unlock()
	if in == nil {
		t.Fatal("createReply was called without the message parameter")
	}
	if in.Subject != "Re: Quarterly plan" || in.Body == nil || in.Body.Content != "Sounds good.\n" || in.Body.ContentType != "text" ||
		len(in.ToRecipients) != 1 || in.ToRecipients[0].EmailAddress.Address != "you@example.com" ||
		len(in.CcRecipients) != 1 || in.CcRecipients[0].EmailAddress.Address != "cc@example.com" ||
		in.BccRecipients == nil || in.From == nil || in.From.EmailAddress.Address != "me@example.com" {
		t.Errorf("createReply message = %+v, want moose's subject, text body, from and recipients", in)
	}
	// The PATCH replaces what createReply pre-filled (sender as To, RE: subject,
	// quoted HTML body) with moose's fields.
	raw, err := c.GetDraftRaw(ctx, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	p, err := mailmsg.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(p.Recipients(), ","); got != "cc@example.com,you@example.com" {
		t.Errorf("recipients = %s, want moose's to and cc only", got)
	}
	if p.Subject != "Re: Quarterly plan" || p.Body != "Sounds good.\n" {
		t.Errorf("subject %q body %q, want moose's", p.Subject, p.Body)
	}
	th, err := c.GetThread(ctx, orig.ThreadID)
	if err != nil {
		t.Fatal(err)
	}
	var inThread bool
	for _, m := range th.Messages {
		inThread = inThread || m.ID == d.ID
	}
	if !inThread {
		t.Errorf("the reply draft is missing from the original's thread %+v", th.Messages)
	}
}

// A reply to a message this mailbox does not hold (sent from another account)
// has nothing to createReply on, so it is created as before.
func TestCreateDraftReplyToAnUnknownMessageFallsBackToAPlainDraft(t *testing.T) {
	c, s := newGraph(t)
	d, err := c.CreateDraft(context.Background(), provider.DraftInput{Raw: reply(t, "<elsewhere@example.com>")})
	if err != nil || d.ID == "" {
		t.Fatalf("draft = %+v, %v", d, err)
	}
	for _, r := range s.Requests() {
		if strings.Contains(r, "createReply") {
			t.Errorf("createReply without an original: %v", s.Requests())
		}
	}
	if last := s.Requests()[len(s.Requests())-1]; last != "POST /v1.0/me/messages" {
		t.Errorf("last request = %s, want POST /me/messages", last)
	}
}

// If the PATCH fails, the reply draft createReply made (holding the quoted
// original, not moose's text) is deleted rather than left behind.
func TestCreateDraftReplyDeletesTheReplyDraftWhenThePatchFails(t *testing.T) {
	c, s := newGraph(t)
	orig := seed(t, s, provider.MailboxInbox, "Quarterly plan", "the original", time.Now(), false)
	s.mu.Lock()
	s.failPatch = true
	s.mu.Unlock()
	if _, err := c.CreateDraft(context.Background(), provider.DraftInput{Raw: reply(t, "<"+orig.ID+"@example.com>")}); err == nil {
		t.Fatal("a failed PATCH must fail the create")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range s.msgs {
		if m.isDraft {
			t.Errorf("draft %s was left behind after the failed PATCH", m.id)
		}
	}
}

// The reply path's failure answers, from a scripted server: each step's error
// fails the create, and a PATCH answer without ids keeps createReply's ids.
func TestCreateDraftReplyFailureAnswers(t *testing.T) {
	const lookup = `{"value":[{"id":"AAMkOrig="}]}`
	const replyDraft = `{"id":"AAMkReply=","internetMessageId":"<r@example.com>","conversationId":"AAQkConv="}`
	cases := []struct {
		name                         string
		lookup, create, patch, purge int
		createBody                   string
		wantErr                      string
	}{
		{name: "lookup fails", lookup: 500, wantErr: "500"},
		{name: "createReply fails", lookup: 200, create: 500, wantErr: "500"},
		{name: "createReply returns no id", lookup: 200, create: 201, createBody: `{}`, wantErr: "no id"},
		{name: "patch and delete both fail", lookup: 200, create: 201, patch: 500, purge: 500, wantErr: "deleting the reply draft"},
		{name: "patch answers without ids", lookup: 200, create: 201, patch: 200},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				status, body := 404, `{"error":{"code":"ErrorItemNotFound","message":"x"}}`
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/v1.0/me/messages":
					status, body = tc.lookup, lookup
				case strings.HasSuffix(r.URL.Path, "/createReply"):
					status, body = tc.create, replyDraft
					if tc.createBody != "" {
						body = tc.createBody
					}
				case r.Method == http.MethodPatch:
					status, body = tc.patch, `{}`
				case strings.HasSuffix(r.URL.Path, "/permanentDelete"):
					status, body = tc.purge, ``
				}
				if status >= 400 {
					body = `{"error":{"code":"ErrorInternalServerError","message":"x"}}`
				}
				w.WriteHeader(status)
				_, _ = w.Write([]byte(body))
			}))
			defer srv.Close()
			g := graphapi.New(nil)
			g.BaseURL = srv.URL + "/v1.0"
			d, err := graph.New(g).CreateDraft(context.Background(), provider.DraftInput{Raw: reply(t, "<orig@example.com>")})
			if tc.wantErr == "" {
				if err != nil || d.ID != "AAMkReply=" || d.MessageID != "<r@example.com>" || d.ThreadID != "AAQkConv=" {
					t.Fatalf("draft = %+v, %v; want createReply's id, Message-ID and conversation", d, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want one containing %q", err, tc.wantErr)
			}
		})
	}
}

// A draft can share the Message-ID it names (an earlier draft of the same
// reply, or a staging copy). It is never the original: with no received or
// sent match, the reply is a plain draft.
func TestCreateDraftReplyNeverAnswersADraft(t *testing.T) {
	c, s := newGraph(t)
	ctx := context.Background()
	first, err := c.CreateDraft(ctx, provider.DraftInput{Raw: approved(t)})
	if err != nil || first.MessageID == "" {
		t.Fatalf("draft = %+v, %v", first, err)
	}
	n := len(s.Requests())
	if _, err := c.CreateDraft(ctx, provider.DraftInput{Raw: reply(t, first.MessageID)}); err != nil {
		t.Fatal(err)
	}
	reqs := s.Requests()[n:]
	for _, r := range reqs {
		if strings.Contains(r, "createReply") {
			t.Errorf("createReply on a draft: %v", reqs)
		}
	}
	if !strings.Contains(reqs[0], "isDraft%20eq%20false") {
		t.Errorf("lookup %s does not exclude drafts", reqs[0])
	}
	if last := reqs[len(reqs)-1]; last != "POST /v1.0/me/messages" {
		t.Errorf("last request = %s, want POST /me/messages", last)
	}
}

// The approved bytes come from GetDraftRaw and are staged as a fresh draft, so
// the reply target must survive that round trip: otherwise the draft threads
// but the message that is sent starts a new conversation (issue #136).
func TestAnApprovedReplyIsSentInTheOriginalsConversation(t *testing.T) {
	c, s := newGraph(t)
	ctx := context.Background()
	orig := seed(t, s, provider.MailboxInbox, "Quarterly plan", "the original", time.Now(), false)
	d, err := c.CreateDraft(ctx, provider.DraftInput{Raw: reply(t, "<"+orig.ID+"@example.com>")})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := c.GetDraftRaw(ctx, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	p, err := mailmsg.Parse(snapshot)
	if want := "<" + orig.ID + "@example.com>"; err != nil || p.InReplyTo != want || p.References != "<root@example.com> "+want {
		t.Errorf("approved In-Reply-To %q References %q (%v), want the original and its chain", p.InReplyTo, p.References, err)
	}
	st, err := c.StageDraft(ctx, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.IssueSend(ctx, st.ID); err != nil {
		t.Fatal(err)
	}
	if got, want := s.msg(st.ID).conv, s.msg(orig.ID).conv; got != want {
		t.Errorf("sent reply is in conversation %q, want the original's %q", got, want)
	}
}

// A Message-ID may have a quoted local part; it is looked up as it is.
func TestCreateDraftReplyFindsAQuotedMessageID(t *testing.T) {
	c, s := newGraph(t)
	orig := seed(t, s, provider.MailboxInbox, "Quarterly plan", "the original", time.Now(), false)
	const id = `<"a b"@example.com>`
	s.mu.Lock()
	s.find(orig.ID).msgID = id
	s.mu.Unlock()
	d, err := c.CreateDraft(context.Background(), provider.DraftInput{Raw: reply(t, id)})
	if err != nil {
		t.Fatal(err)
	}
	if want := s.msg(orig.ID).conv; d.ThreadID != want {
		t.Errorf("reply thread = %q, want the original's %q", d.ThreadID, want)
	}
}

// replyServer answers the reply path with patch and purge for the PATCH and the
// permanentDelete, and counts createReply and permanentDelete calls.
func replyServer(t *testing.T, patch, purge http.HandlerFunc) (c *graph.Client, creates, purges *atomic.Int32) {
	t.Helper()
	creates, purges = new(atomic.Int32), new(atomic.Int32)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet:
			writeJSON(w, map[string]any{"value": []map[string]string{{"id": "AAMkOrig="}}})
		case strings.HasSuffix(r.URL.Path, "/createReply"):
			creates.Add(1)
			writeJSON(w, map[string]string{"id": "AAMkReply="})
		case r.Method == http.MethodPatch:
			patch(w, r)
		case strings.HasSuffix(r.URL.Path, "/permanentDelete"):
			purges.Add(1)
			purge(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	g := graphapi.New(nil)
	g.BaseURL = srv.URL + "/v1.0"
	return graph.New(g), creates, purges
}

// The caller's deadline may be what failed the PATCH, so the cleanup must not
// depend on it.
func TestCreateDraftReplyCleansUpAfterTheCallersDeadline(t *testing.T) {
	release := make(chan struct{})
	c, _, purges := replyServer(t,
		func(http.ResponseWriter, *http.Request) { <-release },
		func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	defer close(release)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	_, err := c.CreateDraft(ctx, provider.DraftInput{Raw: reply(t, "<orig@example.com>")})
	if !errors.Is(err, context.DeadlineExceeded) || purges.Load() != 1 {
		t.Errorf("err = %v with %d deletes, want the deadline and one delete", err, purges.Load())
	}
}

// Callers retry a rate limit by creating the draft again. That is safe only
// when the unfinished reply draft is gone.
func TestCreateDraftReplyIsNotRetriedWhileADraftIsLeftBehind(t *testing.T) {
	throttled := func(w http.ResponseWriter, _ *http.Request) {
		gerr(w, http.StatusTooManyRequests, "error_throttled.json", nil)
	}
	gone := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }
	for _, tc := range []struct {
		name      string
		purge     http.HandlerFunc
		retryable bool
	}{{"deleted", gone, true}, {"left behind", throttled, false}} {
		t.Run(tc.name, func(t *testing.T) {
			c, creates, _ := replyServer(t, throttled, tc.purge)
			_, err := c.CreateDraft(context.Background(), provider.DraftInput{Raw: reply(t, "<orig@example.com>")})
			if err == nil || errors.Is(err, provider.ErrRateLimited) != tc.retryable || creates.Load() != 1 {
				t.Errorf("err = %v after %d creates, want retryable=%v", err, creates.Load(), tc.retryable)
			}
		})
	}
}
