package pages

import (
	"context"
	"encoding/json"
	"html"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/approver/api"
	"github.com/change-fabric/moose/internal/approver/store"
	"github.com/change-fabric/moose/internal/approver/view"
)

func fixtures(t *testing.T) map[string]*view.ApprovalView {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join("..", "testdata", "views", "*.json"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no view fixtures: %v", err)
	}
	out := map[string]*view.ApprovalView{}
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		var v view.ApprovalView
		if err := json.Unmarshal(raw, &v); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		out[strings.TrimSuffix(filepath.Base(p), ".json")] = &v
	}
	return out
}

func page(t *testing.T, v *view.ApprovalView) string {
	t.Helper()
	pv := approvalPage(v)
	pv.CSS = rules(pv)
	b, err := render(pv, "")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The approval page is a function of the ApprovalView alone: it renders what
// the shared fixture says, including fields no request could produce.
func TestTemplatesRenderFromView(t *testing.T) {
	for name, v := range fixtures(t) {
		body := page(t, v)
		if !strings.Contains(body, html.EscapeString(v.Heading)) {
			t.Errorf("%s: the page lacks the view's heading %q", name, v.Heading)
		}
		if v.Message != "" && !strings.Contains(body, html.EscapeString(v.Message)) {
			t.Errorf("%s: the page lacks the view's message", name)
		}
		if v.State != view.StatePending {
			if strings.Contains(body, `id="approve"`) || strings.Contains(body, `data-sha=`) {
				t.Errorf("%s: a %s view is decidable", name, v.State)
			}
			continue
		}
		for _, want := range []string{`data-id="` + v.ID + `"`, `data-sha="` + v.PayloadSHA256 + `"`, html.EscapeString(v.Verb) + ` with passkey`} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: the page lacks %q", name, want)
			}
		}
		if v.From != nil {
			for _, want := range []string{`data-from="` + v.From.AccountID + `"`, html.EscapeString(v.From.Address[:strings.Index(v.From.Address, "@")]), "--acct:" + v.From.Color, html.EscapeString(v.From.ConfirmLabel)} {
				if !strings.Contains(body, want) {
					t.Errorf("%s: the page lacks %q", name, want)
				}
			}
		}
		if v.Mail != nil && !strings.Contains(body, html.EscapeString(v.Mail.Subject)) {
			t.Errorf("%s: the page lacks the subject", name)
		}
		for _, it := range v.Items {
			if !strings.Contains(body, `data-id="`+it.ID+`" data-sha="`+it.PayloadSHA256+`"`) {
				t.Errorf("%s: batch item %s lacks its id and hash", name, it.ID)
			}
		}
		for _, w := range v.Warnings {
			if !strings.Contains(body, "Similar accounts found") || !strings.Contains(body, html.EscapeString(w.Nickname)) {
				t.Errorf("%s: the look-alike warning is not rendered", name)
			}
		}
		if (name == "mail-semantic") != strings.Contains(body, "re-formats the message") {
			t.Errorf("%s: the semantic-match guarantee is shown wrongly", name)
		}
	}

	// A view edited after the fact renders as edited: nothing else feeds the page.
	v := fixtures(t)["mail-single"]
	v.Mail.Subject = "Subject only the view knows"
	v.Mail.To = []view.Recipient{{Address: "only-in-view@view.example"}}
	v.From.Nickname = "ViewNick"
	body := page(t, v)
	for _, want := range []string{"Subject only the view knows", "only-in-view@view.example", "ViewNick"} {
		if !strings.Contains(body, want) {
			t.Errorf("an edited view did not reach the page: lacks %q", want)
		}
	}
}

// Message text is data. Whatever a message says reaches the page as text.
func TestUntrustedBodyEscaped(t *testing.T) {
	v := fixtures(t)["mail-script-body"]
	body := page(t, v)
	for _, bad := range []string{"<script>alert(1)", "<img src=x", "<b>Invoice</b>"} {
		if strings.Contains(body, bad) {
			t.Errorf("untrusted text reached the page as markup: %q", bad)
		}
	}
	for _, want := range []string{"&lt;script&gt;alert(1)&lt;/script&gt;", "&lt;img src=x onerror=alert(2)&gt;", "&lt;b&gt;Invoice&lt;/b&gt;"} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks the escaped text %q", want)
		}
	}
}

// The inline script reads the attributes the template writes and sends them
// on begin under the names the server reads.
func TestScriptEchoesRenderedAttributesOnBegin(t *testing.T) {
	for _, want := range []string{
		"main.dataset.id", "main.dataset.sha", `.batch-item[data-id]`, "el.dataset.sha",
		"payload_sha256: ", "items: rendered()", "body.confirm_from = [main.dataset.from]",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("the page script lacks %q", want)
		}
	}
	body := page(t, fixtures(t)["batch"])
	for _, want := range []string{`id="main"`, `data-id="apr_batch"`, `data-from="acc_work"`, `class="batch-item" data-id="apr_batch_one"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q, which the script reads", want)
		}
	}
}

// The full address leads the FROM banner and the nickname sits under it: the
// address is what tells two accounts apart, so it is what the eye lands on.
func TestBannerLeadsWithAddress(t *testing.T) {
	v := fixtures(t)["mail-single"]
	v.From.Nickname = "WorkNick"
	v.From.ShowNick = true
	body := page(t, v)
	at := strings.Index(v.From.Address, "@")
	full := `class="addr lead"><span class="local">` + html.EscapeString(v.From.Address[:at]) +
		`</span><wbr><span class="at">@</span><span class="domain">` + html.EscapeString(v.From.Address[at+1:]) + `</span>`
	addr := strings.Index(body, full)
	nick := strings.Index(body, `class="nick">WorkNick`)
	if addr < 0 || nick < 0 || addr > nick {
		t.Fatalf("the address must render and precede the nickname: addr at %d, nick at %d", addr, nick)
	}

	// With ShowNick false the template drops the nickname line and the address still leads.
	v.From.ShowNick = false
	if body := page(t, v); strings.Contains(body, `class="nick"`) || !strings.Contains(body, `class="addr lead"`) {
		t.Error("a nickname equal to the address must stay hidden while the address still leads")
	}
}

// An approved send tells the owner to say done in the chat and carries the
// line the page script fills in from /state; a sign-in approval does not.
func TestApprovedPageSaysSayDone(t *testing.T) {
	build := func(kind string) *view.ApprovalView {
		v, err := view.Build(context.Background(), nil, store.Request{ID: "apr_1", Kind: kind, Status: store.StatusApproved}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	body := page(t, build(api.KindEmailSend))
	for _, want := range []string{"<h1>Approved</h1>", html.EscapeString("Approved. It sends on its own; you do not need to return to your chat."), `id="execution"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the approved send page lacks %q", want)
		}
	}
	if body := page(t, build(api.KindDashboardSession)); strings.Contains(body, `id="execution"`) || strings.Contains(body, "Sending now") {
		t.Error("a sign-in approval must not tell the owner to say done")
	}
}

// A send the agent's shell watcher already consumed still shows the execution
// line and polls, so a reload after the consume does not hide it.
func TestConsumedSendKeepsExecutionTracker(t *testing.T) {
	for _, c := range []struct {
		state, kind string
		want        bool
	}{
		{view.StateApproved, api.KindEmailSend, true},
		{view.StateConsumed, api.KindEmailSend, true},
		{view.StateConsumed, api.KindEmailSendBatch, true},
		{view.StateConsumed, api.KindAccountSendEnable, false},
		{view.StatePending, api.KindEmailSend, false},
		{view.StateDenied, api.KindEmailSend, false},
	} {
		if got := approvalPage(&view.ApprovalView{State: c.state, Kind: c.kind}).Exec; got != c.want {
			t.Errorf("%s %s: Exec = %v, want %v", c.state, c.kind, got, c.want)
		}
	}
}

// The tracker keeps polling through a transient /state error (a 500 carries no
// execution) and stops only on a terminal execution.
func TestScriptPollsThroughTransientStateErrors(t *testing.T) {
	for _, want := range []string{"r.ok", "backoff", "expired: ", "uncertain: ", "would_send: "} {
		if !strings.Contains(script, want) {
			t.Errorf("the page script lacks %q", want)
		}
	}
	if strings.Contains(script, `|| !e) return`) {
		t.Error("the tracker still stops when /state answers without an execution")
	}
}

// The script stops polling on exactly the executions the server calls
// terminal, and has words for every value.
func TestScriptTerminalListMatchesServer(t *testing.T) {
	i := strings.Index(script, "var terminal = {")
	if i < 0 {
		t.Fatal("the script has no terminal list")
	}
	list := script[i : i+strings.Index(script[i:], "};")]
	for _, e := range []string{ExecWaitingForAgent, ExecWaitingForEnable, ExecSending, ExecSent, ExecFailed, ExecUncertain, ExecWouldSend, ExecExpired, ExecRetrying, ExecPartial} {
		if got := strings.Contains(list, " "+e+": 1"); got != ExecTerminal(e) {
			t.Errorf("%s: the script treats it as terminal=%v, the server as %v", e, got, ExecTerminal(e))
		}
		if !strings.Contains(script, e+": \"") {
			t.Errorf("the script has no words for %s", e)
		}
	}
}
