package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	estore "github.com/change-fabric/moose/internal/accounts/store"
)

// This file holds the history and workspace rows of the approver table:
//
//	HIST#owner / C#<created>#<id>   sealed content (payload and preview), content_days
//	HIST#owner / M#<created>#<id>   decision metadata, no content, metadata_days
//	OWNQ#owner / <created>#<id>     the owner's open requests, strongly consistent
//	VER#owner  / N                  a counter bumped in the same Transact as every mutation
//
// The request row keeps hashes and metadata only. Old binaries ignore these
// prefixes, so rows written before Deploy 1 stay readable by them; rollback of
// requests created after Deploy 1 to a pre-redesign binary is unsupported,
// because that binary reads Request.Payload and new rows no longer carry it.

// MaxContentBytes bounds payload plus preview in one sealed history row, so the
// item stays under DynamoDB's 400 KB limit with the seal's overhead. The create
// endpoint enforces it for new requests; the migration applies it to old rows,
// keeping the payload and dropping the preview when both cannot fit.
const MaxContentBytes = 300_000

// maxTransactOps is DynamoDB's limit on one TransactWriteItems call.
const maxTransactOps = 100

// ErrBatchTooLarge is returned when deciding a batch needs more writes than one
// transaction allows.
var ErrBatchTooLarge = errors.New("approver store: this batch has too many items to decide in one step; deny it and ask for a smaller one")

func histPK(owner string) string  { return "HIST#" + owner }
func ownqPK(owner string) string  { return "OWNQ#" + owner }
func verPK(owner string) string   { return "VER#" + owner }
func stamp(t time.Time) string    { return t.UTC().Format("20060102T150405.000000000Z") }
func contentSK(r Request) string  { return "C#" + stamp(r.Created) + "#" + r.ID }
func metadataSK(r Request) string { return "M#" + stamp(r.Created) + "#" + r.ID }
func ownqSK(r Request) string     { return stamp(r.Created) + "#" + r.ID }
func (s *Store) verOp(owner string) estore.Op {
	return estore.Op{Kind: estore.OpIncr, Delta: 1, Item: estore.Item{PK: verPK(owner), SK: "N"}}
}

// Version returns the owner's change counter. It rises on every create,
// confirm, approve, deny, expiry and outcome, so a client that sees the same
// number twice knows nothing changed.
func (s *Store) Version(ctx context.Context, owner string) (int64, error) {
	it, ok, err := s.b.Get(ctx, verPK(owner), "N")
	if err != nil || !ok {
		return 0, err
	}
	return it.N, nil
}

// sealed is what a history content row holds before sealing. Preview is the
// preview as the API sent it; PreviewRaw carries it only when it is not JSON.
type sealed struct {
	V          int             `json:"v"`
	Payload    json.RawMessage `json:"payload,omitempty"`
	Preview    json.RawMessage `json:"preview,omitempty"`
	PreviewRaw []byte          `json:"preview_raw,omitempty"`
}

func newSealed(payload, preview []byte) sealed {
	c := sealed{V: 1}
	if len(payload) > 0 {
		c.Payload = payload
	}
	switch {
	case len(preview) == 0:
	case json.Valid(preview):
		c.Preview = preview
	default:
		c.PreviewRaw = preview
	}
	return c
}

func (c sealed) preview() []byte {
	if len(c.Preview) > 0 {
		return c.Preview
	}
	return c.PreviewRaw
}

// contentOp seals payload and preview into the request's history content row.
func (s *Store) contentOp(ctx context.Context, r Request, payload, preview []byte) (estore.Op, error) {
	blob, err := s.seal.Seal(ctx, encode(newSealed(payload, preview)), previewCtx(r.Owner, r.ID))
	if err != nil {
		return estore.Op{}, err
	}
	return estore.Op{Kind: estore.OpPut, Item: estore.Item{
		PK: histPK(r.Owner), SK: contentSK(r), Data: blob, TTL: r.Created.Add(s.content),
	}}, nil
}

// stripped is r as the request row and the owner queue hold it: no content.
func stripped(r Request) Request {
	r.Payload = nil
	return r
}

// HistoryEntry is one decision-metadata row: what a history list shows without
// opening any sealed content. It has no content and no recipient addresses.
type HistoryEntry struct {
	ID            string     `json:"id"`
	Kind          string     `json:"kind"`
	AccountID     string     `json:"account_id,omitempty"`
	Color         string     `json:"color,omitempty"`
	Pattern       string     `json:"pattern,omitempty"`
	ColorIndex    int        `json:"color_index,omitempty"`
	Status        string     `json:"status"`
	Outcome       string     `json:"outcome,omitempty"`
	OutcomeSeq    int64      `json:"outcome_seq,omitempty"`
	OutcomeReason string     `json:"outcome_reason,omitempty"`
	PayloadSHA256 string     `json:"payload_sha256"`
	BatchID       string     `json:"batch_id,omitempty"`
	Created       time.Time  `json:"created"`
	Expires       time.Time  `json:"expires"`
	FromConfirmed *time.Time `json:"from_confirmed_at,omitempty"`
	ApprovedAt    *time.Time `json:"approved_at,omitempty"`
	DeniedAt      *time.Time `json:"denied_at,omitempty"`
	ConsumedAt    *time.Time `json:"consumed_at,omitempty"`
	OutcomeAt     *time.Time `json:"outcome_at,omitempty"`
	// TrustResults are hashed per address, like the request row's.
	TrustResults []estore.TrustResult `json:"trust_results,omitempty"`
}

func entryOf(r Request) HistoryEntry {
	return HistoryEntry{
		ID: r.ID, Kind: r.Kind, AccountID: r.AccountID, Color: r.AccountColor, Pattern: r.AccountPattern,
		ColorIndex: r.AccountColorIndex, Status: r.Status, Outcome: r.Outcome, OutcomeSeq: r.OutcomeSeq,
		OutcomeReason: r.OutcomeReason, PayloadSHA256: r.PayloadSHA256, BatchID: r.BatchID,
		Created: r.Created, Expires: r.Expires, FromConfirmed: r.FromConfirmedAt, ApprovedAt: r.ApprovedAt,
		DeniedAt: r.DeniedAt, ConsumedAt: r.ConsumedAt, OutcomeAt: r.OutcomeAt, TrustResults: r.TrustResults,
	}
}

// sideOps are the writes that accompany every state of a request: the owner
// queue row (present while the request is open, deleted once it is not) and the
// history metadata row. The caller adds one version bump per Transact.
func (s *Store) sideOps(r Request) []estore.Op {
	q := estore.Item{PK: ownqPK(r.Owner), SK: ownqSK(r)}
	qop := estore.Op{Kind: estore.OpDelete, Item: q}
	if r.Open() {
		q.Data, q.TTL = encode(stripped(r)), r.Created.Add(RequestKeep)
		qop = estore.Op{Kind: estore.OpPut, Item: q}
	}
	meta := estore.Item{PK: histPK(r.Owner), SK: metadataSK(r), Data: encode(entryOf(r)), TTL: r.Created.Add(s.meta)}
	return []estore.Op{qop, {Kind: estore.OpPut, Item: meta}}
}

func (s *Store) live(it estore.Item) bool {
	return it.TTL.IsZero() || s.now().Before(it.TTL)
}

// loadContent opens the request's history content row. ErrNotFound when it is
// absent or past its retention.
func (s *Store) loadContent(ctx context.Context, r Request) (sealed, error) {
	it, ok, err := s.b.Get(ctx, histPK(r.Owner), contentSK(r))
	if err != nil {
		return sealed{}, err
	}
	if !ok || !s.live(it) {
		return sealed{}, ErrNotFound
	}
	plain, err := s.seal.Open(ctx, it.Data, previewCtx(r.Owner, r.ID))
	if err != nil {
		return sealed{}, err
	}
	var c sealed
	if err := json.Unmarshal(plain, &c); err != nil {
		return sealed{}, fmt.Errorf("approver store: decode history content %s: %w", r.ID, err)
	}
	return c, nil
}

// Hydrate returns r with Payload filled in. A sealed row has none in the
// request row, so it comes from the history content row; a legacy row, written
// before Deploy 1, still carries it and is read from the request row. Readers
// accept both shapes. ErrNotFound when neither has it any more.
func (s *Store) Hydrate(ctx context.Context, r Request) (Request, error) {
	if len(r.Payload) > 0 {
		return r, nil
	}
	c, err := s.loadContent(ctx, r)
	switch {
	case err == nil && len(c.Payload) > 0:
		r.Payload = c.Payload
		return r, nil
	case err != nil && !errors.Is(err, ErrNotFound):
		return r, err
	}
	if l, lerr := s.load(ctx, r.ID); lerr == nil && len(l.req.Payload) > 0 {
		r.Payload = l.req.Payload
		return r, nil
	}
	return r, ErrNotFound
}

// HistoryContent returns the sealed payload and preview kept for a request for
// content_days, whatever its state. ErrNotFound once they are past retention.
func (s *Store) HistoryContent(ctx context.Context, r Request) (payload, preview []byte, err error) {
	c, err := s.loadContent(ctx, r)
	if err != nil {
		return nil, nil, err
	}
	return c.Payload, c.preview(), nil
}

// History returns the owner's decision metadata, newest first, skipping rows
// past metadata_days (TTL deletion can lag by up to 48 hours).
func (s *Store) History(ctx context.Context, owner string) ([]HistoryEntry, error) {
	items, err := s.b.Query(ctx, histPK(owner), "M#")
	if err != nil {
		return nil, err
	}
	out := make([]HistoryEntry, 0, len(items))
	for _, it := range items {
		if !s.live(it) {
			continue
		}
		var e HistoryEntry
		if err := json.Unmarshal(it.Data, &e); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	slices.Reverse(out)
	return out, nil
}

// previewLook reads the account look out of a preview without depending on the
// api package. Unparseable previews yield the zero look.
func previewLook(preview []byte) (color, pattern string, index int) {
	var p struct {
		Color      string `json:"color"`
		Pattern    string `json:"pattern"`
		ColorIndex int    `json:"color_index"`
	}
	if json.Unmarshal(preview, &p) != nil {
		return "", "", 0
	}
	return p.Color, p.Pattern, p.ColorIndex
}

// ListOwnerQueue returns the owner's open requests from the OWNQ partition,
// which is read strongly consistent and ordered by creation time. Rows carry no
// content.
func (s *Store) ListOwnerQueue(ctx context.Context, owner string) ([]Request, error) {
	items, err := s.b.Query(ctx, ownqPK(owner), "")
	if err != nil {
		return nil, err
	}
	out := make([]Request, 0, len(items))
	for _, it := range items {
		var r Request
		if err := json.Unmarshal(it.Data, &r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

// ---- outcomes ----

// Outcome states moose-email reports (A8). The empty outcome is "authorized".
const (
	OutcomeExecuting = "executing"
	OutcomeSent      = "sent"
	OutcomeFailed    = "failed"
	OutcomeUncertain = "uncertain"
	OutcomeExpired   = "expired"
	// OutcomeWouldSend is a dry run: live sending is off, nothing was sent.
	OutcomeWouldSend = "would_send"
)

// outcomeRank orders the terminal outcomes: sent > uncertain > would_send >
// failed > expired.
// executing is not terminal.
func outcomeRank(o string) int {
	switch o {
	case OutcomeSent:
		return 5
	case OutcomeUncertain:
		return 4
	case OutcomeWouldSend:
		return 3
	case OutcomeFailed:
		return 2
	case OutcomeExpired:
		return 1
	}
	return 0
}

// ValidOutcome reports whether o is a state moose-email may report.
func ValidOutcome(o string) bool {
	return o == OutcomeExecuting || outcomeRank(o) > 0
}

// OutcomeReport is one report from moose-email's ledger. Seq is the ledger
// sequence number of the transition it describes; Seq 0 is for a report made
// before any ledger row exists (rate limited, receipt invalid, blocked).
// Reconcile marks an operator reconcile, the only way uncertain moves to failed.
type OutcomeReport struct {
	State     string
	Seq       int64
	Reason    string
	Reconcile bool
	// Trust is only taken with a sent report.
	Trust []estore.TrustResult
}

// OutcomeResult says what a report did. Applied is true when the stored
// outcome changed; Ignored is true when the report lost to the stored state
// (an older sequence, or lower terminal precedence, or executing after a
// terminal state). A repeat of the stored report is neither.
type OutcomeResult struct {
	Request Request
	Applied bool
	Ignored bool
}

// ApplyOutcome records an outcome with a version-checked write.
//
// The graph is authorized -> executing -> sent | failed | uncertain, with
// authorized -> failed (rate_limited, receipt_invalid, blocked), authorized ->
// expired (receipt lapsed unconsumed) and uncertain -> sent | failed. The
// uncertain -> failed move is an operator reconcile and needs Reconcile.
// Late or conflicting reports resolve by terminal precedence: sent beats
// uncertain beats failed beats expired. A lower report than the stored terminal
// state is acknowledged and not applied, a higher one replaces it, executing
// never overwrites a terminal state, and a report with an older sequence than
// the stored one is ignored. A sequence 0 failed report (a refusal before the
// claim) is provisional: any report at a positive sequence replaces it, and of
// two such refusals the final one (not RetryableRefusal) wins in either order.
// Reporting expired after execution began, or
// anything that is not an outcome, is ErrInvalidTransition. A request that was
// never approved is ErrInvalidTransition too.
func (s *Store) ApplyOutcome(ctx context.Context, id string, rep OutcomeReport, now time.Time) (OutcomeResult, error) {
	if !ValidOutcome(rep.State) || rep.Seq < 0 {
		return OutcomeResult{}, fmt.Errorf("%w: %q is not an outcome", ErrInvalidTransition, rep.State)
	}
	var res OutcomeResult
	r, err := s.mutate(ctx, id, func(r Request) (Request, []estore.Op, error) {
		res = OutcomeResult{}
		if r.Status != StatusApproved && r.Status != StatusConsumed {
			return r, nil, fmt.Errorf("%w: request is %s", ErrInvalidTransition, r.Status)
		}
		cur := r.Outcome
		switch {
		case rep.Seq < r.OutcomeSeq:
			res.Ignored = true
			return r, nil, errNoWrite
		case cur == OutcomeFailed && r.OutcomeSeq == 0 && rep.Seq > 0 && rep.State != OutcomeExpired:
			// A refusal made before the claim (sequence 0) is not final: the
			// retry's own reports replace it, whatever their state, so a claimed
			// send that fails without an executing report still lands.
		case cur == OutcomeFailed && rep.State == OutcomeFailed && r.OutcomeSeq == 0 && rep.Seq == 0:
			// Two refusals before the claim: a final one (an invalid receipt)
			// wins over a retryable one whichever arrives first.
			if RetryableRefusal(r.OutcomeReason) && !RetryableRefusal(rep.Reason) {
				break
			}
			return r, nil, errNoWrite
		case cur == rep.State:
			// moose-email records trust results after the sent report, under a
			// later sequence, so a sent report that adds them is not a repeat.
			if !addsTrust(r, rep) {
				return r, nil, errNoWrite
			}
			r.OutcomeSeq, r.TrustResults = rep.Seq, append([]estore.TrustResult(nil), rep.Trust...)
			res.Applied = true
			return r, nil, nil
		case outcomeRank(cur) > 0: // a terminal state is stored
			if rep.State == OutcomeExecuting {
				res.Ignored = true
				return r, nil, errNoWrite
			}
			reconcile := cur == OutcomeUncertain && rep.State == OutcomeFailed && rep.Reconcile
			if outcomeRank(rep.State) < outcomeRank(cur) && !reconcile {
				res.Ignored = true
				return r, nil, errNoWrite
			}
		default: // authorized or executing
			if rep.State == OutcomeExpired && cur != "" {
				return r, nil, fmt.Errorf("%w: execution already began, so the approval cannot expire", ErrInvalidTransition)
			}
		}
		t := now.UTC()
		r.Outcome, r.OutcomeSeq, r.OutcomeReason, r.OutcomeAt = rep.State, rep.Seq, rep.Reason, &t
		if rep.State == OutcomeSent && len(rep.Trust) > 0 {
			r.TrustResults = append([]estore.TrustResult(nil), rep.Trust...)
		}
		res.Applied = true
		return r, nil, nil
	})
	res.Request = r
	if errors.Is(err, errNoWrite) {
		err = nil
	}
	return res, err
}

// RetryableRefusal reports whether an early (sequence 0) failed reason is one
// that clears on its own: nothing was claimed and the same approval can still
// be sent. The approver pages read the same reasons.
func RetryableRefusal(reason string) bool {
	return reason == "rate_limited" || reason == "blocked" || reason == ReasonWaitingForEnable
}

// ReasonWaitingForEnable is the early failed reason moose-email reports for an
// approved send whose account is still send-off while an enable is open. The
// page shows it as waiting_for_enable; it equals sendflow.ReasonWaitingForEnable
// (a test holds them together).
const ReasonWaitingForEnable = "waiting_for_enable"

func addsTrust(r Request, rep OutcomeReport) bool {
	return rep.State == OutcomeSent && len(rep.Trust) > 0 && len(r.TrustResults) == 0 && rep.Seq > r.OutcomeSeq
}

// ---- migration of legacy request rows ----

// MigrationReport counts what MigrateRequestContent did.
type MigrationReport struct {
	Scanned int // request rows examined
	Legacy  int // rows that still held an unsealed payload
	Sealed  int // legacy rows whose content moved to a history content row
	Dropped int // legacy rows whose content was past content_days or too large to seal, and was dropped
	// Trimmed counts sealed rows whose preview was too large to keep beside the
	// payload and was dropped, so the plaintext still leaves the request row.
	Trimmed int
}

// MigrateRequestContent seals the content of every legacy request row (one that
// still holds Request.Payload) into its history content row, or drops it when
// the request is already past content_days, and rewrites the row without it
// with a write conditional on its version. It also writes the metadata and
// owner queue rows the row lacks. It is idempotent. With dry set it counts and
// writes nothing.
func (s *Store) MigrateRequestContent(ctx context.Context, dry bool) (MigrationReport, error) {
	var rep MigrationReport
	var ids []string
	err := s.b.Scan(ctx, "REQ#", func(it estore.Item) error {
		if it.SK != metaSK {
			return nil
		}
		rep.Scanned++
		var r Request
		if err := json.Unmarshal(it.Data, &r); err != nil {
			return fmt.Errorf("decode %s: %w", it.PK, err)
		}
		if len(r.Payload) > 0 {
			rep.Legacy++
			ids = append(ids, r.ID)
		}
		return nil
	})
	if err != nil || dry {
		return rep, err
	}
	for _, id := range ids {
		sealedRow, dropped, trimmed, err := s.migrateOne(ctx, id)
		if err != nil {
			return rep, fmt.Errorf("migrate %s: %w", id, err)
		}
		switch {
		case dropped:
			rep.Dropped++
		case sealedRow:
			rep.Sealed++
		}
		if trimmed {
			rep.Trimmed++
		}
	}
	return rep, nil
}

func (s *Store) migrateOne(ctx context.Context, id string) (sealedRow, dropped, trimmed bool, err error) {
	err = retry(func() (bool, error) {
		l, err := s.load(ctx, id)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				return true, nil // expired and deleted since the scan
			}
			return false, err
		}
		if len(l.req.Payload) == 0 {
			return true, nil // another run, or a live writer, got there first
		}
		r := l.req
		next := stripped(r)
		var ops []estore.Op
		if s.now().Before(r.Created.Add(s.content)) {
			var preview []byte
			if it, ok, gerr := s.b.Get(ctx, reqPK(id), previewSK); gerr != nil {
				return false, gerr
			} else if ok && s.live(it) {
				if preview, err = s.seal.Open(ctx, it.Data, previewCtx(r.Owner, r.ID)); err != nil {
					return false, err
				}
			}
			if next.AccountColor == "" && next.AccountColorIndex == 0 {
				next.AccountColor, next.AccountPattern, next.AccountColorIndex = previewLook(preview)
			}
			trimmed = false
			switch {
			case len(r.Payload) > MaxContentBytes:
				// Too large to seal in one item: the content is dropped like
				// content past its retention, rather than failing the run with
				// the plaintext still in the request row.
				sealedRow, dropped = false, true
			default:
				if len(r.Payload)+len(preview) > MaxContentBytes {
					preview, trimmed = nil, true
				}
				op, err := s.contentOp(ctx, r, r.Payload, preview)
				if err != nil {
					return false, err
				}
				ops = append(ops, op)
				sealedRow, dropped = true, false
			}
		} else {
			sealedRow, dropped = false, true
		}
		ops = append(ops, l.putOp(next))
		ops = append(ops, s.sideOps(next)...)
		err = s.b.Transact(ctx, ops)
		if lost(err) {
			return false, nil
		}
		return true, err
	})
	return sealedRow, dropped, trimmed, err
}

// CountLegacyContent scans the table and returns the ids of request rows that
// still hold an unsealed payload. The migration command calls it after its
// drain window and fails if the list is not empty.
func (s *Store) CountLegacyContent(ctx context.Context) ([]string, error) {
	var ids []string
	err := s.b.Scan(ctx, "REQ#", func(it estore.Item) error {
		if it.SK != metaSK {
			return nil
		}
		var r Request
		if err := json.Unmarshal(it.Data, &r); err != nil {
			return fmt.Errorf("decode %s: %w", it.PK, err)
		}
		if len(r.Payload) > 0 {
			ids = append(ids, r.ID)
		}
		return nil
	})
	slices.Sort(ids)
	return ids, err
}

// DrainWindow is how long the migration waits before it re-scans: longer than
// the 15 minute receipt life and the 5 minute challenge life, so no pre-Deploy-1
// instance that was mid-request when Deploy 1 finished can still be writing.
const DrainWindow = 30 * time.Minute

// ErrLegacyContentRemains is returned when the re-scan after the drain window
// finds a request row that still holds an unsealed payload. Run the migration
// again; it is idempotent.
var ErrLegacyContentRemains = errors.New("approver store: legacy request rows still hold unsealed content after the drain window")

// MigrateOptions configures RunMigration. Wait sleeps for the drain window;
// tests replace it. A zero Drain skips the wait and the re-scan.
type MigrateOptions struct {
	DryRun bool
	Drain  time.Duration
	Wait   func(ctx context.Context, d time.Duration) error
}

// RunMigration seals every legacy request row, waits out the drain window, then
// re-scans the whole table and fails with ErrLegacyContentRemains (naming the
// request ids) if any unsealed content is left. A dry run counts and neither
// writes nor waits.
func (s *Store) RunMigration(ctx context.Context, o MigrateOptions) (MigrationReport, error) {
	rep, err := s.MigrateRequestContent(ctx, o.DryRun)
	if err != nil || o.DryRun || o.Drain <= 0 {
		return rep, err
	}
	wait := o.Wait
	if wait == nil {
		wait = func(ctx context.Context, d time.Duration) error {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-t.C:
				return nil
			}
		}
	}
	if err := wait(ctx, o.Drain); err != nil {
		return rep, err
	}
	left, err := s.CountLegacyContent(ctx)
	if err != nil {
		return rep, err
	}
	if len(left) > 0 {
		return rep, fmt.Errorf("%w: %d rows, first %s", ErrLegacyContentRemains, len(left), left[0])
	}
	return rep, nil
}
