package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

// The outcome outbox (A8, P1-5). moose-email tells the approver what happened
// to an approved request, so history can say "sent" instead of "approved". The
// push is best effort and must never be lost or block a send, so every ledger
// transition that matters writes an outbox row in the same transaction as the
// ledger row. A push runs inline and deletes the row when it lands; the
// sweeper retries the rest with exponential backoff for up to OutboxMaxAge and
// then raises the operator alarm. A row names the request, the outcome state,
// the ledger sequence and a reason code. It never holds message content.

const (
	// OutboxMaxAge is how long a row is retried before the operator alarm.
	OutboxMaxAge = 7 * 24 * time.Hour
	// OutboxTTL is when an abandoned row is deleted outright.
	OutboxTTL = OutboxMaxAge + 24*time.Hour

	outboxIndex = "OUTBOX"
)

// Push states an outbox row carries, as the approver names them.
const (
	PushExecuting = "executing"
	PushSent      = "sent"
	PushFailed    = "failed"
	PushUncertain = "uncertain"
	// PushWouldSend reports a dry run (email.send.live is off): terminal, and
	// nothing was sent.
	PushWouldSend = "would_send"
	PushExpired   = "expired"
)

// OutboxRow is one outcome waiting to be pushed. Keys: PK
// OUTBOX#<request id>#<seq>, SK META, and the sparse index OUTBOX so the
// sweeper can list the rows that remain.
type OutboxRow struct {
	RequestID string `json:"request_id"`
	Seq       int64  `json:"seq"`
	State     string `json:"state"`
	Reason    string `json:"reason,omitempty"`
	// Reconcile marks an operator's decision on an unknown send or event, the
	// only way uncertain moves to failed at the approver.
	Reconcile bool `json:"reconcile,omitempty"`
	// Trust carries the enrollment results of a sent email.
	Trust    []TrustResult `json:"trust,omitempty"`
	Attempts int           `json:"attempts,omitempty"`
	Next     time.Time     `json:"next"`
	Created  time.Time     `json:"created"`
	// Alarmed is set once the operator alarm was raised for the row, so it is
	// raised once.
	Alarmed bool `json:"alarmed,omitempty"`
}

// Results enrollment records for one approved trust change.
const (
	TrustResultTrusted     = "trusted"
	TrustResultKeptBlocked = "kept_blocked"
	TrustResultFailed      = "failed"
)

// TrustResult is what enrollment did with one trust change. The address is
// kept only as its hash so the ledger, the outbox and the approver's metadata
// hold no recipient address; the approver matches it against the sealed
// content it already holds.
type TrustResult struct {
	AddressSHA256 string `json:"address_sha256"`
	Result        string `json:"result"`
}

// AddressSHA256 is the hex sha256 of an address, lowercased and trimmed.
func AddressSHA256(addr string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(addr))))
	return hex.EncodeToString(sum[:])
}

// ValidTrustResult reports whether r is a result enrollment records.
func ValidTrustResult(r string) bool {
	return r == TrustResultTrusted || r == TrustResultKeptBlocked || r == TrustResultFailed
}

// Outbox is the durable queue of outcomes to push.
type Outbox interface {
	// EnqueueOutcome writes a row on its own, for an outcome that has no ledger
	// transition (rate limited, receipt invalid, blocked). An existing row at the
	// same request and sequence is left alone.
	EnqueueOutcome(ctx context.Context, row OutboxRow, now time.Time) error
	// GetOutbox returns the row, or ErrNotFound once it was pushed.
	GetOutbox(ctx context.Context, requestID string, seq int64) (OutboxRow, error)
	// ListOutbox returns every row still waiting, oldest first. It reads the
	// secondary index, which may lag a moment on DynamoDB.
	ListOutbox(ctx context.Context) ([]OutboxRow, error)
	// PutOutbox rewrites a row's attempt count, next attempt and alarm flag.
	PutOutbox(ctx context.Context, row OutboxRow) error
	// DeleteOutbox removes a pushed row. A missing row is not an error.
	DeleteOutbox(ctx context.Context, requestID string, seq int64) error
}

func outboxPK(requestID string, seq int64) string {
	return fmt.Sprintf("OUTBOX#%s#%d", requestID, seq)
}

func outboxPut(row OutboxRow, cond Cond) Op {
	return Op{Kind: OpPut, Cond: cond, Item: Item{
		PK: outboxPK(row.RequestID, row.Seq), SK: "META", G1: outboxIndex, Data: encode(row),
		TTL: secs(row.Created.Add(OutboxTTL)),
	}}
}

// sendOutcome maps a send ledger state to the outcome it reports. claimed
// reports nothing: it is not execution yet. would_send reports its own
// terminal outcome so the approval page can stop following a dry run.
func sendOutcome(state string) (string, bool) {
	switch state {
	case SendStaging, SendDispatching, SendSubmitted:
		return PushExecuting, true
	case SendSent:
		return PushSent, true
	case SendFailed:
		return PushFailed, true
	case SendUnknown, SendSentMismatch:
		return PushUncertain, true
	case SendWouldSend:
		return PushWouldSend, true
	}
	return "", false
}

func calendarOutcome(state string) (string, bool) {
	switch state {
	case CalendarDispatching:
		return PushExecuting, true
	case CalendarApplied:
		return PushSent, true
	case CalendarFailed:
		return PushFailed, true
	case CalendarUnknown:
		return PushUncertain, true
	}
	return "", false
}

// sendOutbox is the outbox write of the transition that just produced r.
func sendOutbox(r SendRow, from string) []Op {
	st, ok := sendOutcome(r.State)
	if !ok {
		return nil
	}
	reconcile := st == PushFailed && (from == SendUnknown || from == SendSentMismatch)
	return []Op{outboxPut(OutboxRow{RequestID: r.RequestID, Seq: r.Seq, State: st, Reason: r.State, Reconcile: reconcile, Next: r.Updated, Created: r.Updated}, Cond{})}
}

func calendarOutbox(r CalendarRow, from string) []Op {
	st, ok := calendarOutcome(r.State)
	if !ok {
		return nil
	}
	reason := r.State
	if r.State == CalendarFailed && r.Reason != "" {
		reason = r.Reason
	}
	reconcile := st == PushFailed && from == CalendarUnknown
	return []Op{outboxPut(OutboxRow{RequestID: r.RequestID, Seq: r.Seq, State: st, Reason: reason, Reconcile: reconcile, Next: r.Updated, Created: r.Updated}, Cond{})}
}

func (s *impl) EnqueueOutcome(ctx context.Context, row OutboxRow, now time.Time) error {
	if row.RequestID == "" || row.State == "" {
		return errors.New("emailstore: an outbox row needs a request id and a state")
	}
	row.Created, row.Next = now.UTC(), now.UTC()
	err := s.b.Transact(ctx, []Op{outboxPut(row, Cond{Kind: CondAbsent})})
	if _, lost := condIndex(err); lost {
		return nil
	}
	return err
}

func (s *impl) GetOutbox(ctx context.Context, requestID string, seq int64) (OutboxRow, error) {
	r, _, err := load[OutboxRow](ctx, s.b, outboxPK(requestID, seq), "META")
	return r, err
}

func (s *impl) ListOutbox(ctx context.Context) ([]OutboxRow, error) {
	items, err := s.b.QueryIndex(ctx, outboxIndex)
	if err != nil {
		return nil, err
	}
	out := make([]OutboxRow, 0, len(items))
	for _, it := range items {
		r, err := decode[OutboxRow](it)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	sortOutbox(out)
	return out, nil
}

func sortOutbox(rows []OutboxRow) {
	for i := 1; i < len(rows); i++ {
		for j := i; j > 0 && (rows[j].Created.Before(rows[j-1].Created) ||
			rows[j].Created.Equal(rows[j-1].Created) && (rows[j].RequestID < rows[j-1].RequestID ||
				rows[j].RequestID == rows[j-1].RequestID && rows[j].Seq < rows[j-1].Seq)); j-- {
			rows[j], rows[j-1] = rows[j-1], rows[j]
		}
	}
}

func (s *impl) PutOutbox(ctx context.Context, row OutboxRow) error {
	_, err := modify(ctx, s.b, outboxPK(row.RequestID, row.Seq), "META", func(r *OutboxRow) error {
		r.Attempts, r.Next, r.Alarmed = row.Attempts, row.Next, row.Alarmed
		return nil
	})
	if errors.Is(err, ErrNotFound) {
		return nil // pushed in the meantime
	}
	return err
}

func (s *impl) DeleteOutbox(ctx context.Context, requestID string, seq int64) error {
	return s.b.Transact(ctx, []Op{{Kind: OpDelete, Item: Item{PK: outboxPK(requestID, seq), SK: "META"}}})
}
