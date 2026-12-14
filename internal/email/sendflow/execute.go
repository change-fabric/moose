package sendflow

import (
	"context"
	"errors"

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
		out, err := s.Status(ctx, ap.Owner, requestID)
		if err == nil && out.Status == StatusReceiptInvalid {
			return out, errf(CodeReceipt, "%s", out.Note)
		}
		return out, err
	case store.KindAccountSendEnable:
		return s.executeEnable(ctx, ap)
	}
	return StatusOut{}, nil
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
			if _, err := s.Execute(ctx, w.ID); err != nil {
				s.logf("enable: waiting send", "request", w.ID, "err", err.Error())
			}
		}
	}
	return out, nil
}
