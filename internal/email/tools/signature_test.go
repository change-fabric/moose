package tools_test

import (
	"context"
	"strings"
	"testing"

	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/email/mailmsg"
	"github.com/change-fabric/moose/internal/email/tools"
)

// TestDraftsCarryTheAccountSignatureOnce proves a draft provider gets the
// account signature in the stored draft bytes on create, in both parts, and
// that updating the draft keeps exactly one copy.
func TestDraftsCarryTheAccountSignatureOnce(t *testing.T) {
	e := newSendEnv(t, true)
	p := e.sender("acc_a", "a@x.com")
	const sig = "Pat <ops>\nACME"
	if err := e.st.UpdateAccount(context.Background(), "pat", "acc_a", store.AccountPatch{Signature: store.Ptr(sig)}); err != nil {
		t.Fatal(err)
	}
	created := e.draft("acc_a", "a@x.com", map[string]any{"html": "<p>Body text</p>"})
	id := strings.TrimPrefix(created.DraftID, "acc_a:")
	stored := func() mailmsg.Parsed {
		t.Helper()
		_, raw, _ := p.Draft(id)
		m, err := mailmsg.ParseMultipart(raw)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	check := func(when, body string) {
		t.Helper()
		m := stored()
		if got := strings.TrimRight(m.Body, "\n"); got != body+"\n\n-- \n"+sig {
			t.Errorf("%s: text = %q", when, got)
		}
		if !strings.HasSuffix(strings.TrimSpace(m.HTML), "<br><br>-- <br>Pat &lt;ops&gt;<br>ACME") || strings.Count(m.HTML, "-- <br>") != 1 {
			t.Errorf("%s: html = %q", when, m.HTML)
		}
	}
	check("create", "Body text")

	var out tools.DraftOut
	if res := e.call(tools.ToolUpdateDraft, map[string]any{"draft_id": created.DraftID, "from_address": "a@x.com", "subject": "New"}, &out); res.IsError {
		t.Fatal(errText(res))
	}
	check("update without a body", "Body text")
	if res := e.call(tools.ToolUpdateDraft, map[string]any{"draft_id": created.DraftID, "from_address": "a@x.com", "body": "New text"}, &out); res.IsError {
		t.Fatal(errText(res))
	}
	check("update with a new body", "New text")
}

// TestDraftWithoutSignatureIsUnchanged pins that an account with no signature
// stores the body as given.
func TestDraftWithoutSignatureIsUnchanged(t *testing.T) {
	e := newSendEnv(t, true)
	p := e.sender("acc_a", "a@x.com")
	created := e.draft("acc_a", "a@x.com", nil)
	_, raw, _ := p.Draft(strings.TrimPrefix(created.DraftID, "acc_a:"))
	if strings.Contains(string(raw), "-- ") {
		t.Fatalf("unsigned draft has a signature:\n%s", raw)
	}
}

// TestSignedHTMLDraftStillNeedsATextBody pins that the signature cannot
// satisfy the plain-text alternative an HTML draft requires.
func TestSignedHTMLDraftStillNeedsATextBody(t *testing.T) {
	e := newSendEnv(t, true)
	p := e.sender("acc_a", "a@x.com")
	if err := e.st.UpdateAccount(context.Background(), "pat", "acc_a", store.AccountPatch{Signature: store.Ptr("Pat")}); err != nil {
		t.Fatal(err)
	}
	res := e.call(tools.ToolCreateDraft, map[string]any{"account_id": "acc_a", "from_address": "a@x.com", "to": []string{"c@x.com"}, "subject": "s", "body": "", "html": "<p>hi</p>"}, nil)
	if !res.IsError || !strings.HasPrefix(errText(res), "invalid_input:") || p.DraftCount() != 0 {
		t.Fatalf("html without text: %q, drafts %d", errText(res), p.DraftCount())
	}
}
