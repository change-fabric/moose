package sendflow

import (
	"context"
	"errors"
	"time"

	"github.com/change-fabric/moose/internal/accounts/store"
)

// Execute is the one order-independent executor behind send on approval. The
// approver's event, the sweeper's backstop and email_send_status all reach the
// same code by request id, so a repeat is a no-op and a lost event costs only
// a minute.
//
//   - A send or batch goes through Status: it applies an approved enable first
//     (or stays waiting_for_enable), claims the ledger row under a lease, writes
//     the dispatching marker (DispatchStarted) just before the provider call,
//     and sends the sealed snapshot. A stale lease with no marker is retried; one
//     with the marker is judged unknown and never resent.
//   - An enable applies the enable, then runs every approved send of the
//     account that was waiting for it.
//
// A request that is gone or not an executable kind is a no-op. A receipt that
// can never verify is returned as a CodeReceipt error so the sweeper closes it.
func (s *Service) Execute(ctx context.Context, requestID string) (StatusOut, error) {
	ap, err := s.Store.GetApproval(ctx, requestID)
	if errors.Is(err, store.ErrNotFound) {
		return StatusOut{}, nil
	}
	if err != nil {
		return StatusOut{}, errf(CodeInternal, "could not read the request")
	}
	switch ap.Kind {
	case store.KindEmailSend, store.KindEmailSendBatch:
		start := s.now()
		out, err := s.executeSend(ctx, ap)
		if err != nil {
			return out, err
		}
		return s.quickLooks(ctx, ap, start, out), nil
	case store.KindAccountSendEnable:
		return s.executeEnable(ctx, ap)
	}
	return StatusOut{}, nil
}

func (s *Service) executeSend(ctx context.Context, ap store.Approval) (StatusOut, error) {
	out, err := s.Status(ctx, ap.Owner, ap.ID)
	if err == nil && out.Status == StatusReceiptInvalid {
		return out, errf(CodeReceipt, "%s", out.Note)
	}
	return out, err
}

// quickLooks keeps looking for the Sent copy of the native sends in out while
// a look falls due within QuickLookBudget of start. No agent calls back after
// send on approval, so without these looks a send the first look missed stays
// submitted until the sweeper's next tick (#216). The budget is wall-clock
// time from start, so a slow first pass leaves no room for quick looks and the
// event stays inside the Lambda timeout.
func (s *Service) quickLooks(ctx context.Context, ap store.Approval, start time.Time, out StatusOut) StatusOut {
	end := start.Add(QuickLookBudget)
	var prev time.Time
	for {
		due, ok := s.nextQuickLook(ctx, out)
		// A due time that does not move means the last pass made no look (the
		// mailbox could not be opened, say): stop rather than spin.
		if !ok || due.After(end) || s.now().After(end) || !due.After(prev) {
			return out
		}
		prev = due
		if err := s.sleep(ctx, due.Sub(s.now())); err != nil {
			return out
		}
		out = s.lookAgain(ctx, ap, out)
	}
}

// lookAgain asks Status about each submitted or unknown send in out on its
// own. A send with a ledger row only reconciles, so a batch item left queued
// is never sent from here; it waits for the next event or sweeper call. Once
// every item has settled, the batch itself is read once more so it is
// reported done and consumed.
func (s *Service) lookAgain(ctx context.Context, ap store.Approval, out StatusOut) StatusOut {
	if len(out.Items) == 0 {
		next, err := s.Status(ctx, ap.Owner, ap.ID)
		if err != nil {
			s.logf("quick look", "request", ap.ID, "err", err.Error())
			return out
		}
		return next
	}
	settled := true
	for i, it := range out.Items {
		if it.Status == store.SendSubmitted || it.Status == store.SendUnknown {
			next, err := s.Status(ctx, ap.Owner, it.RequestID)
			if err != nil {
				s.logf("quick look", "request", it.RequestID, "err", err.Error())
			} else {
				out.Items[i] = next.ItemStatus
			}
		}
		st := out.Items[i].Status
		if !terminal(st) && st != StatusDenied && st != StatusExpired {
			settled = false
		}
	}
	if !settled {
		return out
	}
	next, err := s.Status(ctx, ap.Owner, ap.ID)
	if err != nil {
		s.logf("quick look", "request", ap.ID, "err", err.Error())
		return out
	}
	return next
}

// nextQuickLook is the earliest due look among the submitted or unknown sends
// in out, and false when there is none.
func (s *Service) nextQuickLook(ctx context.Context, out StatusOut) (time.Time, bool) {
	ids := []string{out.RequestID}
	if len(out.Items) > 0 {
		ids = ids[:0]
		for _, it := range out.Items {
			ids = append(ids, it.RequestID)
		}
	}
	var due time.Time
	for _, id := range ids {
		row, err := s.Store.GetSend(ctx, id)
		if err != nil || !reconcilable(row) || row.ReconcileAttempts >= MaxInlineReconcile {
			continue
		}
		if at := s.nextLook(row); due.IsZero() || at.Before(due) {
			due = at
		}
	}
	return due, !due.IsZero()
}

func (s *Service) sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	if s.Sleep != nil {
		return s.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// executeEnable carries out the one enable request ap. Every error it returns
// is about ap: another enable of the account (an older one whose receipt
// lapsed, say) is judged by its own event and sweep entry, and so is each send
// it then runs.
func (s *Service) executeEnable(ctx context.Context, ap store.Approval) (StatusOut, error) {
	out := s.out(ap, StatusPending, "")
	a, err := s.Store.GetAccount(ctx, ap.Owner, ap.AccountID)
	if errors.Is(err, store.ErrNotFound) {
		return StatusOut{}, nil // the account is gone; nothing to enable
	}
	if err != nil {
		return out, errf(CodeInternal, "could not read the account for this request")
	}
	if !a.SendEnabled {
		fresh, _, err := s.applyEnableRequest(ctx, a, ap)
		if err != nil {
			return out, err
		}
		if !fresh.SendEnabled {
			if cur, gerr := s.Store.GetApproval(ctx, ap.ID); gerr == nil && (cur.Status == store.ApprovalDenied || cur.Status == store.ApprovalExpired) {
				out.Status = cur.Status
			}
			return out, nil // not approved yet, or closed
		}
		a = fresh
	}
	out.Status = "enabled"
	// Sends approved while the account was off were waiting for this. Their
	// failures are theirs: each has its own sweep entry, so they are logged
	// here and never reported as this enable's result.
	for _, kind := range []string{store.KindEmailSend, store.KindEmailSendBatch} {
		aps, err := s.Store.FindApprovals(ctx, kind, a.ID)
		if err != nil {
			s.logf("enable: look up waiting sends", "request", ap.ID, "err", err.Error())
			continue
		}
		for _, w := range aps {
			if w.Owner != a.Owner || w.Status != store.ApprovalPending {
				continue
			}
			// No quick looks here: several waiting sends must not each spend
			// QuickLookBudget inside one invocation.
			if _, err := s.executeSend(ctx, w); err != nil {
				s.logf("enable: waiting send", "request", w.ID, "err", err.Error())
			}
		}
	}
	return out, nil
}
