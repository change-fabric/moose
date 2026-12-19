package tools_test

import (
	"strings"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/email/sendflow"
	"github.com/change-fabric/moose/internal/email/tools"
)

// ask makes one pending send request from account and returns its output.
func (e *sendEnv) ask(account, from, subject string, extra map[string]any) tools.RequestSendOut {
	e.t.Helper()
	d := e.draft(account, from, map[string]any{"subject": subject})
	args := map[string]any{"account_id": account, "from_address": from, "draft_id": d.DraftID}
	for k, v := range extra {
		args[k] = v
	}
	var out tools.RequestSendOut
	if res := e.call(tools.ToolRequestSend, args, &out); res.IsError {
		e.t.Fatalf("request send: %s", errText(res))
	}
	return out
}

func selections(out tools.RequestSendOut) map[string]string {
	m := map[string]string{}
	for _, b := range out.Bundle {
		m[b.RequestID] = b.Selection
	}
	return m
}

func TestRequestSendReturnsBundleURL(t *testing.T) {
	e := newSendEnv(t, true)
	e.sender("acc_a", "a@x.com")
	e.sender("acc_b", "b@x.com")
	first := e.ask("acc_a", "a@x.com", "one", nil)
	if first.BundleURL != "" || len(first.Bundle) != 0 {
		t.Fatalf("no bundle_with, yet a link: %+v", first)
	}
	// A new request from another account joins the earlier one.
	second := e.ask("acc_b", "b@x.com", "two", map[string]any{"bundle_with": []string{first.RequestID}})
	if !strings.Contains(second.BundleURL, "/approve/queue?select=") ||
		!strings.Contains(second.BundleURL, second.RequestID) || !strings.Contains(second.BundleURL, first.RequestID) {
		t.Fatalf("bundle_url = %q", second.BundleURL)
	}
	if strings.Contains(second.BundleURL, "/approve/r/") {
		t.Errorf("the link must be the queue, not one request: %q", second.BundleURL)
	}
	// bundle_with alone builds the link and creates nothing.
	creates := e.ap.Creates
	var only tools.RequestSendOut
	if res := e.call(tools.ToolRequestSend, map[string]any{"bundle_with": []string{first.RequestID, second.RequestID}}, &only); res.IsError {
		t.Fatalf("bundle only: %s", errText(res))
	}
	if only.BundleURL != second.BundleURL && !strings.Contains(only.BundleURL, first.RequestID) || e.ap.Creates != creates {
		t.Fatalf("only = %+v, creates %d -> %d", only, creates, e.ap.Creates)
	}
}

func TestBundleWithRejectsForeignExpiredOrOver25(t *testing.T) {
	e := newSendEnv(t, true)
	e.sender("acc_a", "a@x.com")
	good := e.ask("acc_a", "a@x.com", "good", nil)
	denied := e.ask("acc_a", "a@x.com", "denied", nil)
	e.ap.Deny(denied.RequestID)
	// A request that belongs to another owner.
	if _, _, err := e.st.CreateApproval(t.Context(), store.Approval{ID: "req-other", Owner: "someone-else", Kind: store.KindEmailSend, IdempotencyKey: "k-other",
		ApprovalURL: "https://" + "x.example/approve/r/req-other", Status: store.ApprovalPending, Created: now, Expires: now.Add(time.Hour)}, now); err != nil {
		t.Fatal(err)
	}
	creates := e.ap.Creates
	for name, with := range map[string][]string{
		"foreign":  {good.RequestID, "req-other"},
		"unknown":  {good.RequestID, "nope"},
		"denied":   {good.RequestID, denied.RequestID},
		"over 25":  append([]string{good.RequestID}, repeat("nope", 25)...),
		"too many": nil,
	} {
		if with == nil {
			continue
		}
		args := map[string]any{"account_id": "acc_a", "from_address": "a@x.com", "bundle_with": with,
			"draft_id": e.draft("acc_a", "a@x.com", map[string]any{"subject": name}).DraftID}
		res := e.call(tools.ToolRequestSend, args, nil)
		if !res.IsError || !strings.HasPrefix(errText(res), "bundle_invalid:") {
			t.Errorf("%s: %q, want bundle_invalid", name, errText(res))
		}
	}
	if e.ap.Creates != creates {
		t.Error("a refused bundle still created a request")
	}
	res := e.call(tools.ToolRequestSend, map[string]any{"bundle_with": []string{good.RequestID, "req-other", "nope", denied.RequestID}}, nil)
	msg := errText(res)
	for _, id := range []string{"req-other", "nope", denied.RequestID} {
		if !strings.Contains(msg, id) {
			t.Errorf("bundle_invalid does not name %s: %s", id, msg)
		}
	}
	if strings.Contains(msg, good.RequestID) || strings.Contains(msg, "select=") {
		t.Errorf("names a good id or carries a link: %s", msg)
	}
	// 25 existing plus one new is over the cap; 24 plus one is not.
	var ids []string
	for i := 0; i < 25; i++ {
		ids = append(ids, e.ask("acc_a", "a@x.com", "n"+string(rune('a'+i)), nil).RequestID)
	}
	d := e.draft("acc_a", "a@x.com", map[string]any{"subject": "over"})
	res = e.call(tools.ToolRequestSend, map[string]any{"account_id": "acc_a", "from_address": "a@x.com", "draft_id": d.DraftID, "bundle_with": ids}, nil)
	if !strings.HasPrefix(errText(res), "bundle_invalid:") {
		t.Errorf("25 + 1: %q", errText(res))
	}
	var ok tools.RequestSendOut
	if r := e.call(tools.ToolRequestSend, map[string]any{"bundle_with": ids}, &ok); r.IsError || ok.BundleURL == "" {
		t.Errorf("exactly 25: %s %+v", errText(r), ok)
	}
}

func repeat(s string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = s + string(rune('a'+i))
	}
	return out
}

func TestBundleLinkReportsSelectionStatusPerID(t *testing.T) {
	e := newSendEnv(t, true)
	e.sender("acc_a", "a@x.com")
	a := e.ask("acc_a", "a@x.com", "a", nil)
	b := e.ask("acc_a", "a@x.com", "b", nil)
	e.ap.Deny(b.RequestID)
	// A call that creates a request lists every id it bundled, selected.
	c := e.ask("acc_a", "a@x.com", "c", map[string]any{"bundle_with": []string{a.RequestID}})
	if got := selections(c); got[a.RequestID] != sendflow.SelectionSelected || got[c.RequestID] != sendflow.SelectionSelected || len(got) != 2 || c.BundleURL == "" {
		t.Fatalf("created + bundled = %v, url %q", got, c.BundleURL)
	}
	got := selections(e.bundleOnly(t, a.RequestID, b.RequestID, "nope"))
	if got[a.RequestID] != sendflow.SelectionSelected || got[b.RequestID] != sendflow.SelectionNotPending || got["nope"] != sendflow.SelectionUnknown {
		t.Fatalf("selections = %v", got)
	}
}

// bundleOnly reads the status of every id the way the tool does, so the
// not-selectable ones can be inspected (the tool itself refuses them).
func (e *sendEnv) bundleOnly(t *testing.T, ids ...string) tools.RequestSendOut {
	t.Helper()
	return tools.RequestSendOut{Bundle: e.d.Send.Bundle(t.Context(), "pat", ids).Entries}
}

func TestBundleItemExpiresBetweenLinkAndReview(t *testing.T) {
	e := newSendEnv(t, true)
	e.sender("acc_a", "a@x.com")
	a := e.ask("acc_a", "a@x.com", "a", nil)
	b := e.ask("acc_a", "a@x.com", "b", nil)
	var out tools.RequestSendOut
	if r := e.call(tools.ToolRequestSend, map[string]any{"bundle_with": []string{a.RequestID, b.RequestID}}, &out); r.IsError || out.BundleURL == "" {
		t.Fatalf("link: %s %+v", errText(r), out)
	}
	// b expires after the link was built.
	e.ap.Deny(b.RequestID)
	res := e.call(tools.ToolRequestSend, map[string]any{"bundle_with": []string{a.RequestID, b.RequestID}}, &out)
	if !res.IsError || !strings.HasPrefix(errText(res), "bundle_invalid:") || !strings.Contains(errText(res), b.RequestID+" (not_pending)") {
		t.Fatalf("rebuilt link: %q", errText(res))
	}
	if strings.Contains(errText(res), "select=") {
		t.Error("a link was returned with a not-pending item")
	}
	// The same holds when time passes: past its expiry the item is not_pending.
	saved := now
	defer func() { now = saved }()
	now = now.Add(48 * time.Hour)
	if got := e.d.Send.Bundle(t.Context(), "pat", []string{a.RequestID}); got.URL != "" || got.Entries[0].Selection != sendflow.SelectionNotPending {
		t.Errorf("after expiry: %+v", got)
	}
}

func TestBundleWithRefusesDraftsBatchBeforeCreating(t *testing.T) {
	e := newSendEnv(t, true)
	e.sender("acc_a", "a@x.com")
	good := e.ask("acc_a", "a@x.com", "good", nil)
	d1 := e.draft("acc_a", "a@x.com", map[string]any{"subject": "one"})
	d2 := e.draft("acc_a", "a@x.com", map[string]any{"subject": "two"})
	creates := e.ap.Creates
	res := e.call(tools.ToolRequestSend, map[string]any{"account_id": "acc_a", "from_address": "a@x.com",
		"drafts": []string{d1.DraftID, d2.DraftID}, "bundle_with": []string{good.RequestID}}, nil)
	if !res.IsError || !strings.HasPrefix(errText(res), "bundle_invalid:") {
		t.Errorf("got %q, want bundle_invalid", errText(res))
	}
	if e.ap.Creates != creates {
		t.Error("a refused batch bundle still created a request")
	}
}
