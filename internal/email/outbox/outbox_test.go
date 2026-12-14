package outbox_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/accounts/store/sqlite"
	"github.com/change-fabric/moose/internal/approver/api"
	"github.com/change-fabric/moose/internal/email/outbox"
)

var ctx = context.Background()

var t0 = time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

// spy records the ops of every committed transaction.
type spy struct {
	store.Backend
	mu   sync.Mutex
	txs  [][]store.Op
	fail error
}

func (s *spy) Transact(ctx context.Context, ops []store.Op) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail != nil {
		return s.fail
	}
	err := s.Backend.Transact(ctx, ops)
	if err == nil {
		s.txs = append(s.txs, append([]store.Op(nil), ops...))
	}
	return err
}

func (s *spy) last() []store.Op { s.mu.Lock(); defer s.mu.Unlock(); return s.txs[len(s.txs)-1] }

func newStore(t *testing.T) (store.Store, *spy) {
	t.Helper()
	b, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "e.db"))
	if err != nil {
		t.Fatal(err)
	}
	sp := &spy{Backend: b}
	st := store.NewWithClock(sp, func() time.Time { return t0 })
	t.Cleanup(func() { _ = st.Close() })
	return st, sp
}

func claim(t *testing.T, st store.Store, id string) {
	t.Helper()
	if err := st.ClaimSend(ctx, store.SendRow{RequestID: id, Owner: "pat", AccountID: "acc_1", Created: t0}, 10); err != nil {
		t.Fatal(err)
	}
}

func hasOp(ops []store.Op, pkPrefix string) bool {
	for _, op := range ops {
		if op.Kind == store.OpPut && strings.HasPrefix(op.Item.PK, pkPrefix) {
			return true
		}
	}
	return false
}

// A ledger transition and its outbox row are one transaction: both commit or
// neither does.
func TestOutboxWrittenWithLedgerTransition(t *testing.T) {
	st, sp := newStore(t)
	claim(t, st, "apr_1")
	if rows, _ := st.ListOutbox(ctx); len(rows) != 0 {
		t.Fatalf("a claim reports nothing yet: %+v", rows)
	}
	if _, err := st.AdvanceSend(ctx, "apr_1", store.SendClaimed, store.SendDispatching, "", t0); err != nil {
		t.Fatal(err)
	}
	ops := sp.last()
	if !hasOp(ops, "SEND#apr_1") || !hasOp(ops, "OUTBOX#apr_1#1") {
		t.Fatalf("the transition's Transact lacks the ledger row or the outbox row: %+v", ops)
	}
	if _, err := st.AdvanceSend(ctx, "apr_1", store.SendDispatching, store.SendSent, "msg-1", t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	rows, err := st.ListOutbox(ctx)
	if err != nil || len(rows) != 2 {
		t.Fatalf("outbox = %+v, %v", rows, err)
	}
	if rows[0].State != store.PushExecuting || rows[0].Seq != 1 || rows[1].State != store.PushSent || rows[1].Seq != 2 {
		t.Fatalf("outbox rows = %+v, want executing seq 1 then sent seq 2", rows)
	}

	// A transition that loses its condition writes no outbox row and moves nothing.
	if _, err := st.AdvanceSend(ctx, "apr_1", store.SendDispatching, store.SendUnknown, "", t0); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("stale transition: %v", err)
	}
	// A transaction that fails writes neither.
	claim(t, st, "apr_2")
	sp.fail = errors.New("backend down")
	if _, err := st.AdvanceSend(ctx, "apr_2", store.SendClaimed, store.SendDispatching, "", t0); err == nil {
		t.Fatal("the advance must fail while the backend is down")
	}
	sp.fail = nil
	if row, _ := st.GetSend(ctx, "apr_2"); row.State != store.SendClaimed || row.Seq != 0 {
		t.Errorf("a failed transition moved the ledger: %+v", row)
	}
	if _, err := st.GetOutbox(ctx, "apr_2", 1); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a failed transition left an outbox row: %v", err)
	}
	if rows, _ = st.ListOutbox(ctx); len(rows) != 2 {
		t.Errorf("outbox grew to %d rows", len(rows))
	}

	// would_send is a dry run: it reports its own terminal outcome so the
	// approval page can stop following it.
	claim(t, st, "apr_3")
	if _, err := st.AdvanceSend(ctx, "apr_3", store.SendClaimed, store.SendWouldSend, "", t0); err != nil {
		t.Fatal(err)
	}
	if ob, err := st.GetOutbox(ctx, "apr_3", 1); err != nil || ob.State != store.PushWouldSend {
		t.Errorf("a dry run reports would_send: %+v, %v", ob, err)
	}

	// FailSend and PatchSend write one too; an operator's failed after unknown is a reconcile.
	claim(t, st, "apr_4")
	if _, err := st.AdvanceSend(ctx, "apr_4", store.SendClaimed, store.SendDispatching, "", t0); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AdvanceSend(ctx, "apr_4", store.SendDispatching, store.SendUnknown, "", t0); err != nil {
		t.Fatal(err)
	}
	if err := st.FailSend(ctx, "apr_4", store.SendUnknown, t0); err != nil {
		t.Fatal(err)
	}
	last, err := st.GetOutbox(ctx, "apr_4", 3)
	if err != nil || last.State != store.PushFailed || !last.Reconcile {
		t.Fatalf("operator fail = %+v, %v; want failed with reconcile", last, err)
	}
	if u, _ := st.GetOutbox(ctx, "apr_4", 2); u.State != store.PushUncertain {
		t.Fatalf("unknown reports uncertain: %+v", u)
	}
	claim(t, st, "apr_5")
	if _, err := st.PatchSend(ctx, "apr_5", store.SendClaimed, store.SendStaging, store.SendPatch{StagingID: "stg"}, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PatchSend(ctx, "apr_5", store.SendStaging, store.SendStaging, store.SendPatch{SentID: "x"}, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetOutbox(ctx, "apr_5", 1); err != nil {
		t.Errorf("staging reports executing: %v", err)
	}
	if _, err := st.GetOutbox(ctx, "apr_5", 2); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a patch that keeps the state reported again: %v", err)
	}

	// The calendar ledger does the same.
	if err := st.ClaimCalendarRequest(ctx, store.CalendarRow{RequestID: "apr_c", Owner: "pat", AccountID: "acc_1", Operation: "create", Created: t0}, 10); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AdvanceCalendarRequest(ctx, "apr_c", store.CalendarClaimed, store.CalendarDispatching, "", t0); err != nil {
		t.Fatal(err)
	}
	if !hasOp(sp.last(), "OUTBOX#apr_c#1") || !hasOp(sp.last(), "CALREQ#apr_c") {
		t.Fatalf("calendar transition lacks its outbox row: %+v", sp.last())
	}
	if err := st.FailCalendarRequest(ctx, "apr_c", store.CalendarDispatching, "stale", t0); err != nil {
		t.Fatal(err)
	}
	if c, err := st.GetOutbox(ctx, "apr_c", 2); err != nil || c.State != store.PushFailed || c.Reason != "stale" {
		t.Fatalf("calendar fail = %+v, %v", c, err)
	}
}

// An outbox row names the request, the state, the sequence and a reason code.
// It never holds recipients, a subject, a body or an address.
func TestOutboxHoldsNoPayload(t *testing.T) {
	b, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "e.db"))
	if err != nil {
		t.Fatal(err)
	}
	st := store.NewWithClock(b, func() time.Time { return t0 })
	t.Cleanup(func() { _ = st.Close() })
	const marker = "MARKER-rcpt@secret.example"
	// The approval carries the content; the ledger row and the outbox must not.
	if _, _, err := st.CreateApproval(ctx, store.Approval{ID: "apr_1", Owner: "pat", AccountID: "acc_1", IdempotencyKey: "k1", Kind: store.KindEmailSend, Payload: json.RawMessage(`{"recipients":["` + marker + `"]}`), Status: store.ApprovalPending, Created: t0, Expires: t0.Add(time.Hour)}, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	claim(t, st, "apr_1")
	for _, step := range [][2]string{{store.SendClaimed, store.SendDispatching}, {store.SendDispatching, store.SendSent}} {
		if _, err := st.AdvanceSend(ctx, "apr_1", step[0], step[1], "provider-msg-1", t0); err != nil {
			t.Fatal(err)
		}
	}
	// Trust results name the recipient only by hash.
	if _, err := st.RecordSendTrust(ctx, "apr_1", []store.TrustResult{{AddressSHA256: store.AddressSHA256(marker), Result: store.TrustResultTrusted}}, t0); err != nil {
		t.Fatal(err)
	}
	if err := st.EnqueueOutcome(ctx, store.OutboxRow{RequestID: "apr_9", Seq: 0, State: store.PushFailed, Reason: "rate_limited"}, t0); err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{"request_id": true, "seq": true, "state": true, "reason": true, "reconcile": true, "attempts": true, "next": true, "created": true, "alarmed": true, "trust": true}
	seen := 0
	if err := b.Scan(ctx, "OUTBOX#", func(it store.Item) error {
		seen++
		if bytes.Contains(it.Data, []byte("secret.example")) || bytes.Contains(it.Data, []byte("provider-msg-1")) {
			t.Errorf("%s holds payload or provider data: %s", it.PK, it.Data)
		}
		var row map[string]any
		if err := json.Unmarshal(it.Data, &row); err != nil {
			t.Fatal(err)
		}
		for k := range row {
			if !allowed[k] {
				t.Errorf("%s has the field %q, which is not ids, state, seq, retry state, a reason code or hashed trust results", it.PK, k)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if seen != 4 {
		t.Fatalf("saw %d outbox rows, want 4", seen)
	}
}

// fakePush is the approver's outcome endpoint.
type fakePush struct {
	mu     sync.Mutex
	got    []api.OutcomeBody
	ids    []string
	err    error
	status int
}

func (f *fakePush) PushOutcome(_ context.Context, id string, in api.OutcomeBody) (api.OutcomeResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return api.OutcomeResponse{}, f.err
	}
	f.got, f.ids = append(f.got, in), append(f.ids, id)
	return api.OutcomeResponse{RequestID: id, Outcome: in.State, Applied: true}, nil
}

func (f *fakePush) states() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, g := range f.got {
		out = append(out, g.State)
	}
	return out
}

type tclock struct{ t time.Time }

func (c *tclock) now() time.Time { return c.t }

func ledger(t *testing.T, st store.Store, id string) {
	t.Helper()
	claim(t, st, id)
	for _, step := range [][2]string{{store.SendClaimed, store.SendDispatching}, {store.SendDispatching, store.SendSent}} {
		if _, err := st.AdvanceSend(ctx, id, step[0], step[1], "", t0); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDrainPushesInOrderAndDeletesRows(t *testing.T) {
	st, _ := newStore(t)
	ledger(t, st, "apr_1")
	p := &fakePush{}
	r := &outbox.Runner{Store: st, Push: p, Now: func() time.Time { return t0 }}
	r.Drain(ctx, "apr_1", 2)
	if got := p.states(); len(got) != 2 || got[0] != "executing" || got[1] != "sent" {
		t.Fatalf("pushed %v, want executing then sent", got)
	}
	if rows, _ := st.ListOutbox(ctx); len(rows) != 0 {
		t.Fatalf("pushed rows were not deleted: %+v", rows)
	}
	r.Drain(ctx, "apr_1", 2) // nothing left: a no-op
	if len(p.got) != 2 {
		t.Fatalf("a second drain pushed again: %v", p.states())
	}
}

func TestDrainCarriesTrustResultsInTheOutcomeBody(t *testing.T) {
	st, _ := newStore(t)
	ledger(t, st, "apr_1")
	results := []store.TrustResult{
		{AddressSHA256: store.AddressSHA256("a@x.org"), Result: store.TrustResultTrusted},
		{AddressSHA256: store.AddressSHA256("b@x.org"), Result: store.TrustResultKeptBlocked},
	}
	row, err := st.RecordSendTrust(ctx, "apr_1", results, t0)
	if err != nil {
		t.Fatal(err)
	}
	p := &fakePush{}
	r := &outbox.Runner{Store: st, Push: p, Now: func() time.Time { return t0 }}
	r.Drain(ctx, "apr_1", row.Seq)
	if len(p.got) != 3 {
		t.Fatalf("pushed %+v, want executing, sent, then sent with results", p.got)
	}
	if len(p.got[1].Trust) != 0 {
		t.Errorf("the plain sent report carried results: %+v", p.got[1])
	}
	last := p.got[2]
	if last.State != store.PushSent || last.Seq != row.Seq || !reflect.DeepEqual(last.Trust, results) {
		t.Fatalf("last push = %+v, want sent at %d with %+v", last, row.Seq, results)
	}
}

func TestFailedPushBacksOffAndNeverBlocks(t *testing.T) {
	st, _ := newStore(t)
	ledger(t, st, "apr_1")
	clk := &tclock{t: t0}
	p := &fakePush{err: &api.Error{Status: http.StatusBadGateway, Code: "http_502"}}
	r := &outbox.Runner{Store: st, Push: p, Now: clk.now}
	r.Drain(ctx, "apr_1", 2) // fails; must return, not panic or block
	rows, _ := st.ListOutbox(ctx)
	if len(rows) != 2 {
		t.Fatalf("a failed push must keep both rows: %+v", rows)
	}
	first, _ := st.GetOutbox(ctx, "apr_1", 1)
	if first.Attempts != 1 || !first.Next.Equal(t0.Add(outbox.BaseDelay)) {
		t.Fatalf("after one failure: %+v, want attempts 1 and next in %v", first, outbox.BaseDelay)
	}
	// Drain stopped at the first failure, so the second row is still due; the
	// first is waiting out its backoff.
	if rep, err := r.Sweep(ctx); err != nil || rep.Waiting != 1 || rep.Pushed != 0 || rep.Failed != 1 {
		t.Fatalf("a sweep before the backoff = %+v, %v", rep, err)
	}
	// The approver recovers; the next sweep after the backoff pushes both.
	p.err = nil
	clk.t = t0.Add(outbox.BaseDelay + time.Second)
	rep, err := r.Sweep(ctx)
	if err != nil || rep.Pushed != 2 {
		t.Fatalf("sweep after the backoff = %+v, %v", rep, err)
	}
	if rows, _ := st.ListOutbox(ctx); len(rows) != 0 {
		t.Fatalf("rows remain: %+v", rows)
	}
	if got := p.states(); len(got) != 2 {
		t.Fatalf("pushed %v", got)
	}
}

func TestBackoffDoublesToItsCap(t *testing.T) {
	if outbox.Delay(1) != outbox.BaseDelay || outbox.Delay(2) != 2*outbox.BaseDelay || outbox.Delay(3) != 4*outbox.BaseDelay {
		t.Errorf("delays %v %v %v, want doubling from %v", outbox.Delay(1), outbox.Delay(2), outbox.Delay(3), outbox.BaseDelay)
	}
	if outbox.Delay(60) != outbox.MaxDelay {
		t.Errorf("delay at 60 attempts = %v, want the cap %v", outbox.Delay(60), outbox.MaxDelay)
	}
}

func TestRowsTheApproverRefusesAreDroppedAndOldOnesAlarmOnce(t *testing.T) {
	st, _ := newStore(t)
	ledger(t, st, "apr_gone")
	clk := &tclock{t: t0}
	p := &fakePush{err: &api.Error{Status: http.StatusNotFound, Code: "not_found"}}
	var alarms []string
	r := &outbox.Runner{Store: st, Push: p, Now: clk.now, Alarm: func(kind string, _ ...any) { alarms = append(alarms, kind) }}
	if rep, err := r.Sweep(ctx); err != nil || rep.Pushed != 2 {
		t.Fatalf("rows for a request the approver no longer has: %+v, %v; want them dropped", rep, err)
	}
	if rows, _ := st.ListOutbox(ctx); len(rows) != 0 {
		t.Fatalf("refused rows were kept: %+v", rows)
	}

	// An approver that stays down for a week raises the alarm, once.
	ledger(t, st, "apr_down")
	p.err = &api.Error{Status: http.StatusServiceUnavailable, Code: "http_503"}
	for range 3 {
		clk.t = clk.t.Add(store.OutboxMaxAge / 2)
		if _, err := r.Sweep(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if len(alarms) != 2 { // two rows, one alarm each
		t.Fatalf("alarms = %v, want one per stuck row", alarms)
	}
	clk.t = clk.t.Add(time.Hour)
	if _, err := r.Sweep(ctx); err != nil || len(alarms) != 2 {
		t.Fatalf("a stuck row alarmed again: %v, %v", alarms, err)
	}
}

// Rows that are alarmed or backing off must not fill the sweep window and
// starve a newer row that is due.
func TestSweepWindowSkipsIneligibleRowsFirst(t *testing.T) {
	st, _ := newStore(t)
	clk := &tclock{t: t0}
	p := &fakePush{}
	r := &outbox.Runner{Store: st, Push: p, Now: clk.now}
	// 205 rows still backing off, older than the one due row.
	for i := 0; i < 205; i++ {
		row := store.OutboxRow{RequestID: "apr_wait" + string(rune('A'+i%26)) + string(rune('a'+i/26)), Seq: 0, State: store.PushFailed}
		if err := st.EnqueueOutcome(ctx, row, t0.Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}
		row.Created, row.Attempts, row.Next = t0.Add(-time.Hour), 1, t0.Add(time.Hour)
		if err := st.PutOutbox(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.EnqueueOutcome(ctx, store.OutboxRow{RequestID: "apr_due", Seq: 0, State: store.PushFailed}, t0); err != nil {
		t.Fatal(err)
	}
	rep, err := r.Sweep(ctx)
	if err != nil || rep.Pushed != 1 || rep.Waiting != 205 {
		t.Fatalf("sweep = %+v, %v; want the due row pushed past 205 waiting ones", rep, err)
	}
}

// blockingPush waits for its context, like an approver that does not answer.
type blockingPush struct{}

func (blockingPush) PushOutcome(ctx context.Context, _ string, _ api.OutcomeBody) (api.OutcomeResponse, error) {
	<-ctx.Done()
	return api.OutcomeResponse{}, ctx.Err()
}

// An inline drain has a total budget: a slow approver costs a send call at
// most that long, and the row stays for the sweeper with its attempt recorded.
func TestDrainIsBoundedByItsBudget(t *testing.T) {
	st, _ := newStore(t)
	ledger(t, st, "apr_1")
	r := &outbox.Runner{Store: st, Push: blockingPush{}, Now: func() time.Time { return t0 }, Budget: 50 * time.Millisecond}
	start := time.Now()
	r.Drain(ctx, "apr_1", 2)
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("drain took %v with a 50ms budget", d)
	}
	rows, _ := st.ListOutbox(ctx)
	if len(rows) != 2 {
		t.Fatalf("rows = %+v, want both kept for the sweeper", rows)
	}
	first, _ := st.GetOutbox(ctx, "apr_1", 1)
	if first.Attempts != 1 {
		t.Errorf("the timed-out attempt was not recorded: %+v", first)
	}
	if outbox.InlineBudget >= 10*time.Second {
		t.Errorf("the default inline budget %v leaves no time to return a send status", outbox.InlineBudget)
	}
}
