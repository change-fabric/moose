package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	estore "github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/approver/receipt"
)

// ErrChanged is returned when a request is no longer what the owner was shown.
var ErrChanged = errors.New("approver store: request changed since it was shown")

// MaxBulk is how many requests one bulk approval may decide (A10). Each takes
// three writes in the deciding transaction, which keeps 25 well under
// DynamoDB's limit of 100.
const MaxBulk = 25

// HistoryCursor is the opaque position after a history entry.
func HistoryCursor(e HistoryEntry) string { return stamp(e.Created) + "#" + e.ID }

// HistoryPage returns up to limit history entries, newest first, that come
// after the cursor (empty for the first page), and the cursor of the next page
// ("" at the end). Entries past metadata_days are skipped like History does.
func (s *Store) HistoryPage(ctx context.Context, owner, after string, limit int, keep func(HistoryEntry) bool) ([]HistoryEntry, string, error) {
	all, err := s.History(ctx, owner)
	if err != nil {
		return nil, "", err
	}
	if limit <= 0 {
		limit = 50
	}
	var out []HistoryEntry
	for _, e := range all {
		if (after != "" && HistoryCursor(e) >= after) || (keep != nil && !keep(e)) {
			continue
		}
		if len(out) == limit {
			return out, HistoryCursor(out[len(out)-1]), nil
		}
		out = append(out, e)
	}
	return out, "", nil
}

// HistoryEntryByID returns the owner's history entry for a request id, or
// ErrNotFound.
func (s *Store) HistoryEntryByID(ctx context.Context, owner, id string) (HistoryEntry, error) {
	all, err := s.History(ctx, owner)
	if err != nil {
		return HistoryEntry{}, err
	}
	for _, e := range all {
		if e.ID == id {
			return e, nil
		}
	}
	return HistoryEntry{}, ErrNotFound
}

// RequestOf is the request row an entry describes, with what content lookups
// need (owner, id, created). It holds no content.
func (e HistoryEntry) RequestOf(owner string) Request {
	return Request{
		ID: e.ID, Owner: owner, Kind: e.Kind, AccountID: e.AccountID, PayloadSHA256: e.PayloadSHA256,
		Status: e.Status, Created: e.Created, Expires: e.Expires, BatchID: e.BatchID,
	}
}

// ContentUntil is when an entry's sealed content stops being readable.
func (s *Store) ContentUntil(e HistoryEntry) time.Time { return e.Created.Add(s.content) }

// loadAll loads every bound request.
func (s *Store) loadAll(ctx context.Context, items []BoundItem) ([]loaded, error) {
	out := make([]loaded, 0, len(items))
	for _, it := range items {
		l, err := s.load(ctx, it.ID)
		if err != nil {
			return nil, fmt.Errorf("bulk item %s: %w", it.ID, err)
		}
		out = append(out, l)
	}
	return out, nil
}

// PutBulkChallengeConfirmingFrom stores a bulk approve challenge and records
// the FROM confirmation of every request in c.Items that check marks as
// needing one, in one Transact (D7): all happen or none. check runs against
// each request as it is inside that write and aborts it with its own error.
func (s *Store) PutBulkChallengeConfirmingFrom(ctx context.Context, c Challenge, now time.Time, check func(Request) (confirm bool, err error)) error {
	if len(c.Items) == 0 || len(c.Items) > MaxBulk {
		return fmt.Errorf("approver store: a bulk approval holds 1 to %d requests", MaxBulk)
	}
	return retry(func() (bool, error) {
		ls, err := s.loadAll(ctx, c.Items)
		if err != nil {
			return true, err
		}
		var ops []estore.Op
		for _, l := range ls {
			if err := pendingOnly(l.req, now); err != nil {
				return true, fmt.Errorf("bulk item %s: %w", l.req.ID, err)
			}
			confirm, err := check(l.req)
			if err != nil {
				return true, fmt.Errorf("bulk item %s: %w", l.req.ID, err)
			}
			next := l.req
			if confirm && next.FromConfirmedAt == nil {
				t := now.UTC()
				next.FromConfirmedAt = &t
			}
			ops = append(ops, l.putOp(next))
			ops = append(ops, s.sideOps(next)...)
		}
		ops = append(ops, estore.Op{
			Kind: estore.OpPut, Item: estore.Item{PK: chalPK(c.Hash), SK: metaSK, Data: encode(c), TTL: c.Expires.Add(time.Minute)},
			Cond: estore.Cond{Kind: estore.CondAbsent},
		}, s.verOp(c.Owner))
		if len(ops) > maxTransactOps {
			return true, ErrBatchTooLarge
		}
		err = s.b.Transact(ctx, ops)
		if lost(err) {
			return false, nil
		}
		return true, err
	})
}

// ApproveMany approves every request in items in one Transact, each with its
// own receipt from sign, or none at all. Inside that write each request must
// still be pending, carry the bound payload hash and, where check says so, have
// its FROM confirmation recorded; otherwise nothing is approved and the error
// wraps ErrChanged, ErrNeedsFromConfirm, ErrExpired or ErrInvalidTransition and
// names the request.
func (s *Store) ApproveMany(ctx context.Context, items []BoundItem, now time.Time, needsFrom func(Request) bool, sign func(Request) (receipt.Receipt, error)) ([]Request, error) {
	if len(items) == 0 || len(items) > MaxBulk {
		return nil, fmt.Errorf("approver store: a bulk approval holds 1 to %d requests", MaxBulk)
	}
	var out []Request
	err := retry(func() (bool, error) {
		ls, err := s.loadAll(ctx, items)
		if err != nil {
			return true, err
		}
		var ops []estore.Op
		out = out[:0]
		for i, l := range ls {
			r := l.req
			if err := pendingOnly(r, now); err != nil {
				return true, fmt.Errorf("bulk item %s: %w", r.ID, err)
			}
			if r.PayloadSHA256 != items[i].PayloadSHA256 {
				return true, fmt.Errorf("bulk item %s: %w", r.ID, ErrChanged)
			}
			if needsFrom(r) && r.FromConfirmedAt == nil {
				return true, fmt.Errorf("bulk item %s: %w", r.ID, ErrNeedsFromConfirm)
			}
			t := now.UTC()
			r.Status, r.ApprovedAt = StatusApproved, &t
			rc, err := sign(r)
			if err != nil {
				return true, err
			}
			r.Receipt, r.ApprovalExpires = &rc, &rc.Body.ExpiresAt
			ops = append(ops, l.putOp(r))
			ops = append(ops, s.sideOps(r)...)
			out = append(out, r)
		}
		ops = append(ops, s.verOp(ls[0].req.Owner))
		if len(ops) > maxTransactOps {
			return true, ErrBatchTooLarge
		}
		err = s.b.Transact(ctx, ops)
		if lost(err) {
			return false, nil
		}
		return true, err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// BulkDigest is the payload hash a bulk challenge is bound to: the sorted
// items, one line each.
func BulkDigest(items []BoundItem) string {
	var b strings.Builder
	b.WriteString("moose-approver-bulk\n")
	for _, it := range items {
		b.WriteString(it.ID + "\t" + it.PayloadSHA256 + "\t" + it.AccountID + "\n")
	}
	return Hash(b.String())
}
