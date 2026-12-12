package main

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/accounts/store/sqlite"
	"github.com/change-fabric/moose/internal/approver/api"
	"github.com/change-fabric/moose/internal/email/outbox"
)

type flakyApprover struct {
	down bool
	got  []string
}

func (f *flakyApprover) PushOutcome(_ context.Context, _ string, in api.OutcomeBody) (api.OutcomeResponse, error) {
	if f.down {
		return api.OutcomeResponse{}, &api.Error{Status: http.StatusServiceUnavailable, Code: "http_503"}
	}
	f.got = append(f.got, in.State)
	return api.OutcomeResponse{Applied: true}, nil
}

// The sweeper runs the outbox step: rows the inline push could not deliver are
// retried after their backoff and deleted once they land.
func TestSweeperRetriesOutbox(t *testing.T) {
	ctx := context.Background()
	st, err := sqlite.OpenStore(ctx, filepath.Join(t.TempDir(), "e.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.ClaimSend(ctx, store.SendRow{RequestID: "apr_1", Owner: "owner", AccountID: "acc_1", Created: now}, 10); err != nil {
		t.Fatal(err)
	}
	for _, step := range [][2]string{{store.SendClaimed, store.SendDispatching}, {store.SendDispatching, store.SendSent}} {
		if _, err := st.AdvanceSend(ctx, "apr_1", step[0], step[1], "", now); err != nil {
			t.Fatal(err)
		}
	}
	clk := now
	ap := &flakyApprover{down: true}
	run := &outbox.Runner{Store: st, Push: ap, Now: func() time.Time { return clk }, Log: quiet()}

	// The approver is down: the step does not fail the sweeper, and the rows stay.
	if err := runOutbox(ctx, quiet(), run); err != nil {
		t.Fatalf("a down approver must not fail the sweeper run: %v", err)
	}
	if rows, _ := st.ListOutbox(ctx); len(rows) != 2 {
		t.Fatalf("rows after a failed pass = %d, want 2", len(rows))
	}
	// Before the backoff passes nothing is retried.
	if err := runOutbox(ctx, quiet(), run); err != nil || len(ap.got) != 0 {
		t.Fatalf("an early pass pushed %v, %v", ap.got, err)
	}
	// After it, with the approver back, both land in order and the rows go.
	ap.down = false
	clk = now.Add(outbox.Delay(2) + time.Second)
	if err := runOutbox(ctx, quiet(), run); err != nil {
		t.Fatal(err)
	}
	if len(ap.got) != 2 || ap.got[0] != "executing" || ap.got[1] != "sent" {
		t.Fatalf("pushed %v, want executing then sent", ap.got)
	}
	if rows, _ := st.ListOutbox(ctx); len(rows) != 0 {
		t.Fatalf("rows after a good pass: %+v", rows)
	}
	// No sweeper wired is not an error, and a store failure is.
	if err := runOutbox(ctx, quiet(), nil); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	if err := runOutbox(ctx, quiet(), run); err == nil {
		t.Fatalf("a closed store must fail the step, got %v", err)
	}
}

func TestOutboxMetricLineCountsStuckRows(t *testing.T) {
	line := outboxMetricLine(outbox.Report{Escalated: 2, Failed: 3, Pushed: 1}, now)
	for _, want := range []string{`"Namespace":"Moose/Outbox"`, `"OutcomePushStuck":2`, `"OutcomePushFailed":3`, `"OutcomePushed":1`} {
		if !strings.Contains(line, want) {
			t.Errorf("metric line lacks %s: %s", want, line)
		}
	}
}
