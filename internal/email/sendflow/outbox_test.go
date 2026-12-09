package sendflow_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/approver/api"
	"github.com/change-fabric/moose/internal/email/outbox"
)

// pushLog is the approver's outcome endpoint as the send engine sees it.
type pushLog struct {
	mu  sync.Mutex
	got []api.OutcomeBody
	err error
}

func (p *pushLog) PushOutcome(_ context.Context, id string, in api.OutcomeBody) (api.OutcomeResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.err != nil {
		return api.OutcomeResponse{}, p.err
	}
	p.got = append(p.got, in)
	return api.OutcomeResponse{RequestID: id, Outcome: in.State, Applied: true}, nil
}

func (p *pushLog) summary() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var parts []string
	for _, g := range p.got {
		parts = append(parts, g.State+"/"+string(rune('0'+g.Seq)))
	}
	return strings.Join(parts, " ")
}

func withOutbox(r *rig) (*pushLog, *outbox.Runner) {
	p := &pushLog{}
	run := &outbox.Runner{Store: r.st, Push: p, Now: r.clk.Now}
	r.svc.Outbox = run
	return p, run
}

func TestSendPushesOutcomesInline(t *testing.T) {
	r := newRig(t, true)
	p, _ := withOutbox(r)
	id := r.approved(r.draft("a@example.com", "s", "b"))
	if out := r.status(id); out.Status != store.SendSent {
		t.Fatalf("status = %+v", out)
	}
	if got := p.summary(); got != "executing/1 sent/2 sent/3" {
		t.Fatalf("pushed %q, want executing at 1, sent at 2, then sent with the trust results at 3", got)
	}
	if rows, _ := r.st.ListOutbox(ctx); len(rows) != 0 {
		t.Fatalf("pushed rows were not deleted: %+v", rows)
	}
	// A replay of the terminal status pushes nothing again.
	r.status(id)
	if got := p.summary(); got != "executing/1 sent/2 sent/3" {
		t.Fatalf("a replay pushed %q", got)
	}
}

func TestSendNeverWaitsOnAFailingApproverAndTheSweeperCatchesUp(t *testing.T) {
	r := newRig(t, true)
	p, run := withOutbox(r)
	p.err = &api.Error{Status: http.StatusBadGateway, Code: "http_502"}
	id := r.approved(r.draft("a@example.com", "s", "b"))
	out := r.status(id)
	if out.Status != store.SendSent || len(r.prov.SentMessages()) != 1 {
		t.Fatalf("a failing approver changed the send: %+v, sent %d", out, len(r.prov.SentMessages()))
	}
	rows, _ := r.st.ListOutbox(ctx)
	if len(rows) != 3 {
		t.Fatalf("outbox = %+v, want the three outcomes waiting", rows)
	}
	p.err = nil
	r.clk.Advance(time.Hour)
	rep, err := run.Sweep(ctx)
	if err != nil || rep.Pushed != 3 {
		t.Fatalf("sweep = %+v, %v", rep, err)
	}
	if got := p.summary(); got != "executing/1 sent/2 sent/3" {
		t.Fatalf("pushed %q", got)
	}
}

func TestEarlyRefusalsAreReportedAsFailed(t *testing.T) {
	r := newRig(t, true)
	p, _ := withOutbox(r)
	id := r.approved(r.draft("a@example.com", "s", "b"))
	if err := r.st.UpdateAccount(ctx, r.acct.Owner, r.acct.ID, store.AccountPatch{SendEnabled: store.Ptr(false)}); err != nil {
		t.Fatal(err)
	}
	if out := r.status(id); out.Status != "blocked" {
		t.Fatalf("status = %+v", out)
	}
	if got := p.summary(); got != "failed/0" || p.got[0].Reason != "blocked" {
		t.Fatalf("pushed %q reason %q, want failed at sequence 0 with reason blocked", got, p.got[0].Reason)
	}
	// Re-enabled, the same approval still goes through, and its outcomes follow.
	if err := r.st.UpdateAccount(ctx, r.acct.Owner, r.acct.ID, store.AccountPatch{SendEnabled: store.Ptr(true)}); err != nil {
		t.Fatal(err)
	}
	if out := r.status(id); out.Status != store.SendSent {
		t.Fatalf("after re-enable: %+v", out)
	}
	if got := p.summary(); got != "failed/0 executing/1 sent/2 sent/3" {
		t.Fatalf("pushed %q", got)
	}
}

func TestOutboxRowsOfARealSendCarryNoContent(t *testing.T) {
	r := newRig(t, true)
	p, _ := withOutbox(r)
	p.err = errors.New("down")
	const marker = "outbox-marker-recipient@secret.example"
	id := r.approved(r.draft(marker, "SECRET-SUBJECT", "SECRET-BODY"))
	r.status(id)
	rows, _ := r.st.ListOutbox(ctx)
	if len(rows) == 0 {
		t.Fatal("no outbox rows to inspect")
	}
	raw, _ := json.Marshal(rows)
	for _, s := range []string{"secret.example", "SECRET-SUBJECT", "SECRET-BODY", "rfc822"} {
		if strings.Contains(string(raw), s) {
			t.Errorf("an outbox row carries %q: %s", s, raw)
		}
	}
}
