// Package store is moose-approver's persistence: approval requests and their
// encrypted previews, single-use WebAuthn challenges, passkey credentials and
// hashed single-use enrollment tokens. It runs on the same Backend contract as
// the email store (DynamoDB table `moose-approver` in production, SQLite for
// local runs), so every conditional write here is atomic on both.
//
// Retention rules the tests pin down:
//   - the live preview (headers, body text) lives in its own sealed row, with a
//     ttl of at most 24 hours from creation, and is deleted on deny, on expiry
//     and on consume;
//   - the full content of a request (canonical payload and preview) is also
//     kept KMS-sealed in a history content row for content_days (default 90),
//     and the decision metadata (kind, account, state, times, outcome, no
//     content, no recipient addresses) in a history metadata row for
//     metadata_days (default 365); TTL deletes both, readers check expiry;
//   - request rows keep hashes and metadata only, from Deploy 1 on. Readers
//     still accept a legacy row that holds the unsealed payload until
//     cmd/moose-migrate-request-content has sealed it;
//   - every mutation bumps the owner's version counter in the same Transact;
//   - challenges and enrollment tokens are consumed by a conditional delete
//     before they are honoured, so a replay finds nothing.
package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/change-fabric/moose/internal/accounts/envelope"
	estore "github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/approver/receipt"
)

// Errors compared with errors.Is.
var (
	ErrNotFound          = errors.New("approver store: not found")
	ErrConflict          = errors.New("approver store: conflict")
	ErrIdempotencyReuse  = errors.New("approver store: idempotency key reused with a different payload")
	ErrInvalidTransition = errors.New("approver store: state does not allow this")
	ErrExpired           = errors.New("approver store: expired")
	ErrNeedsFromConfirm  = errors.New("approver store: the FROM account has not been confirmed")
	ErrAlreadyConsumed   = errors.New("approver store: already consumed")
)

// Request statuses.
const (
	StatusPending  = "pending"
	StatusDenied   = "denied"
	StatusExpired  = "expired"
	StatusApproved = "approved"
	StatusConsumed = "consumed"
)

// Retention.
const (
	RequestLifetime = 15 * time.Minute // a request can be decided for this long
	ReceiptLifetime = 15 * time.Minute // a receipt is valid for this long after approval
	PreviewMaxTTL   = 24 * time.Hour
	RequestKeep     = 7 * 24 * time.Hour // request rows (hashes only) outlive previews
	// Defaults for history retention (D1), overridden by approver.history in moose.yaml.
	DefaultContentRetention  = 90 * 24 * time.Hour
	DefaultMetadataRetention = 365 * 24 * time.Hour
	ChallengeTTL             = 5 * time.Minute
	EnrollTTL                = 15 * time.Minute
)

// Request is one approval request. It holds no message content: Payload is
// only ever set on a legacy row written before Deploy 1, or in memory by
// Hydrate.
type Request struct {
	ID             string `json:"id"`
	Owner          string `json:"owner"`
	Kind           string `json:"kind"`
	IdempotencyKey string `json:"idempotency_key"`
	AccountID      string `json:"account_id,omitempty"`
	FromAddress    string `json:"from_address,omitempty"`
	// ClientID names the application a dashboard-session request signs in,
	// so the API can cap open sign-ins per application.
	ClientID string `json:"client_id,omitempty"`
	// PayloadSHA256 covers Payload. A batch whose items were dropped at
	// approval has its payload and hash rewritten to the approved list;
	// OrigPayloadSHA256 keeps the hash it was created with.
	PayloadSHA256     string          `json:"payload_sha256"`
	OrigPayloadSHA256 string          `json:"orig_payload_sha256,omitempty"`
	Payload           json.RawMessage `json:"payload,omitempty"`
	Status            string          `json:"status"`
	Created           time.Time       `json:"created"`
	Expires           time.Time       `json:"expires"`
	FromConfirmedAt   *time.Time      `json:"from_confirmed_at,omitempty"`
	ApprovedAt        *time.Time      `json:"approved_at,omitempty"`
	DeniedAt          *time.Time      `json:"denied_at,omitempty"`
	ConsumedAt        *time.Time      `json:"consumed_at,omitempty"`
	Claimant          string          `json:"claimant,omitempty"`
	// BatchID names the batch request that approved or dropped this item.
	BatchID string `json:"batch_id,omitempty"`
	// Receipt is set once approved. An item approved through a batch carries
	// no receipt of its own: the batch's receipt covers it.
	Receipt *receipt.Receipt `json:"receipt,omitempty"`
	// ApprovalExpires is when the approval stops being consumable: the
	// receipt's expiry, also for an item approved through a batch.
	ApprovalExpires *time.Time `json:"approval_expires,omitempty"`
	// AccountColor, AccountPattern and AccountColorIndex are the sender
	// account's look when the request was made. They are display metadata, not
	// content.
	AccountColor      string `json:"account_color,omitempty"`
	AccountPattern    string `json:"account_pattern,omitempty"`
	AccountColorIndex int    `json:"account_color_index,omitempty"`
	// Outcome is what moose-email reported after approval: executing, sent,
	// failed, uncertain or expired (see ApplyOutcome). Empty means authorized,
	// nothing reported yet. OutcomeSeq is the ledger sequence of that report.
	Outcome       string     `json:"outcome,omitempty"`
	OutcomeSeq    int64      `json:"outcome_seq,omitempty"`
	OutcomeReason string     `json:"outcome_reason,omitempty"`
	OutcomeAt     *time.Time `json:"outcome_at,omitempty"`
	// TrustResults is what enrollment did with each trust change of a sent
	// email. Addresses are hashed, so the row still holds no recipient.
	TrustResults []estore.TrustResult `json:"trust_results,omitempty"`
}

// Open reports whether the request still counts as outstanding.
func (r Request) Open() bool { return r.Status == StatusPending || r.Status == StatusApproved }

// Challenge is one single-use WebAuthn ceremony, keyed by the hash of its challenge.
type Challenge struct {
	Hash string `json:"hash"`
	// Purpose is "approve", "deny", "register" or "queue-login".
	Purpose       string   `json:"purpose"`
	Owner         string   `json:"owner"`
	RequestID     string   `json:"request_id"`
	PayloadSHA256 string   `json:"payload_sha256"`
	Drops         []string `json:"drops,omitempty"`
	// Items are the requests and payload hashes the client said it rendered
	// when it began (P0-1). Finish recomputes them from the live rows and
	// refuses on any difference.
	Items []BoundItem `json:"items,omitempty"`
	// Acks are the requests whose look-alike warning the owner acknowledged
	// in a bulk approval; finish requires exactly the set the begin required.
	Acks    []string        `json:"acks,omitempty"`
	Session json.RawMessage `json:"session"`
	Expires time.Time       `json:"expires"`
}

// BoundItem is one request id with the payload hash the client rendered for it.
type BoundItem struct {
	ID            string `json:"id"`
	PayloadSHA256 string `json:"payload_sha256"`
	// AccountID is the sending account of the request, recorded by a bulk
	// begin from the live row. A client never sends it.
	AccountID string `json:"account_id,omitempty"`
}

// Credential is a stored passkey. Data is the go-webauthn credential as JSON.
type Credential struct {
	Owner   string          `json:"owner"`
	ID      string          `json:"id"`
	Data    json.RawMessage `json:"data"`
	Created time.Time       `json:"created"`
}

// EnrollToken is a first-passkey enrollment token, kept only as its hash.
type EnrollToken struct {
	Hash    string    `json:"hash"`
	Owner   string    `json:"owner"`
	Expires time.Time `json:"expires"`
}

// Store is the approver's store.
type Store struct {
	b    estore.Backend
	seal envelope.Sealer
	now  func() time.Time
	// content and meta are how long history content and metadata rows live.
	content, meta time.Duration
}

// New returns a Store over b. seal encrypts previews.
func New(b estore.Backend, seal envelope.Sealer) *Store { return NewWithClock(b, seal, time.Now) }

// NewWithClock is New with an injectable clock.
func NewWithClock(b estore.Backend, seal envelope.Sealer, now func() time.Time) *Store {
	return &Store{b: b, seal: seal, now: now, content: DefaultContentRetention, meta: DefaultMetadataRetention}
}

// WithRetention sets how long history content and history metadata live
// (approver.history.content_days and metadata_days). A zero duration keeps the
// default. It returns s for chaining and must be called before the store is used.
func (s *Store) WithRetention(content, metadata time.Duration) *Store {
	if content > 0 {
		s.content = content
	}
	if metadata > 0 {
		s.meta = metadata
	}
	return s
}

// Close closes the backend.
func (s *Store) Close() error { return s.b.Close() }

// ---- keys ----

func reqPK(id string) string { return "REQ#" + id }

const (
	metaSK    = "META"
	previewSK = "PREVIEW"
)

func openKey(owner string) string { return "OPEN#" + owner }

func idemPK(owner string) string { return "IDEM#" + owner }

// Hash returns the hex sha256 of a secret value, the key form for tokens and challenges.
func Hash(v string) string {
	h := sha256.Sum256([]byte(v))
	return hex.EncodeToString(h[:])
}

var idEnc = base32.StdEncoding.WithPadding(base32.NoPadding)

// NewRequestID returns "apr_" and 26 lowercase base32 characters (128 bits).
func NewRequestID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(fmt.Sprintf("approver store: random: %v", err))
	}
	return "apr_" + strings.ToLower(idEnc.EncodeToString(b[:]))
}

// NewToken returns a 256-bit URL-safe secret.
func NewToken() string {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(fmt.Sprintf("approver store: random: %v", err))
	}
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func encode(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("approver store: encode %T: %v", v, err))
	}
	return b
}

func previewCtx(owner, id string) envelope.Context {
	// The envelope context needs {owner, account_id}; the request id takes the
	// second slot so a sealed preview opens only for its own request.
	return envelope.Context{Owner: owner, AccountID: id}
}

type loaded struct {
	req  Request
	item estore.Item
}

func (s *Store) load(ctx context.Context, id string) (loaded, error) {
	it, ok, err := s.b.Get(ctx, reqPK(id), metaSK)
	if err != nil {
		return loaded{}, err
	}
	if !ok {
		return loaded{}, ErrNotFound
	}
	var r Request
	if err := json.Unmarshal(it.Data, &r); err != nil {
		return loaded{}, fmt.Errorf("approver store: decode request %s: %w", id, err)
	}
	return loaded{r, it}, nil
}

// putOp writes r back at version l.item.Ver+1, conditional on that version.
func (l loaded) putOp(r Request) estore.Op {
	it := l.item
	it.Data = encode(r)
	it.Ver = l.item.Ver + 1
	it.G1 = ""
	if r.Open() {
		it.G1 = openKey(r.Owner)
	}
	return estore.Op{Kind: estore.OpPut, Item: it, Cond: estore.Cond{Kind: estore.CondVer, Ver: l.item.Ver}}
}

func previewDelete(id string) estore.Op {
	return estore.Op{Kind: estore.OpDelete, Item: estore.Item{PK: reqPK(id), SK: previewSK}}
}

func lost(err error) bool {
	var ce *estore.CondError
	return errors.As(err, &ce)
}

// withSide appends the owner queue and history metadata writes for next and one
// version bump to ops, so the counter moves in the same Transact as the change.
func (s *Store) withSide(next Request, ops ...estore.Op) []estore.Op {
	ops = append(ops, s.sideOps(next)...)
	return append(ops, s.verOp(next.Owner))
}

// retry runs fn until it commits or fails for a reason other than a lost race.
func retry(fn func() (stop bool, err error)) error {
	for range 10 {
		stop, err := fn()
		if stop || err != nil {
			return err
		}
	}
	return fmt.Errorf("%w: too much contention", ErrConflict)
}

// ---- requests ----

// CreateRequest stores r (status pending) with its preview, sealed. Calling it
// again with the same owner and idempotency key returns the stored request and
// created=false, or ErrIdempotencyReuse if the payload hash differs.
func (s *Store) CreateRequest(ctx context.Context, r Request, preview []byte) (Request, bool, error) {
	return s.create(ctx, r, preview, nil)
}

// create is CreateRequest with extra conditional writes in the same
// transaction. If one of them loses its condition, it returns errSlotTaken.
func (s *Store) create(ctx context.Context, r Request, preview []byte, extra []estore.Op) (Request, bool, error) {
	if r.ID == "" || r.Owner == "" || r.Kind == "" || r.IdempotencyKey == "" || r.PayloadSHA256 == "" {
		return Request{}, false, errors.New("approver store: request needs id, owner, kind, idempotency key and payload hash")
	}
	r.Status = StatusPending
	r.OrigPayloadSHA256 = r.PayloadSHA256
	r.AccountColor, r.AccountPattern, r.AccountColorIndex = previewLook(preview)
	payload := r.Payload
	r.Payload = nil // the request row never holds content (A13); it goes to the sealed history row
	sealed, err := s.seal.Seal(ctx, preview, previewCtx(r.Owner, r.ID))
	if err != nil {
		return Request{}, false, err
	}
	hist, err := s.contentOp(ctx, r, payload, preview)
	if err != nil {
		return Request{}, false, err
	}
	keep := r.Created.Add(RequestKeep)
	ptr, _ := json.Marshal(map[string]string{"request_id": r.ID, "payload_sha256": r.PayloadSHA256})
	ops := []estore.Op{
		{Kind: estore.OpPut, Item: estore.Item{PK: reqPK(r.ID), SK: metaSK, G1: openKey(r.Owner), Data: encode(r), TTL: keep}, Cond: estore.Cond{Kind: estore.CondAbsent}},
		{Kind: estore.OpPut, Item: estore.Item{PK: reqPK(r.ID), SK: previewSK, Data: sealed, TTL: r.Created.Add(PreviewMaxTTL)}},
		{Kind: estore.OpPut, Item: estore.Item{PK: idemPK(r.Owner), SK: Hash(r.IdempotencyKey), Data: ptr, TTL: keep}, Cond: estore.Cond{Kind: estore.CondAbsent}},
		hist,
	}
	ops = append(ops, s.sideOps(r)...)
	firstExtra := len(ops)
	ops = append(ops, extra...)
	ops = append(ops, s.verOp(r.Owner))
	err = s.b.Transact(ctx, ops)
	var ce *estore.CondError
	switch {
	case err == nil:
		return r, true, nil
	case errors.As(err, &ce) && ce.Index >= firstExtra && ce.Index < firstExtra+len(extra):
		return Request{}, false, errSlotTaken
	case errors.As(err, &ce) && ce.Index == 2:
		it, ok, gerr := s.b.Get(ctx, idemPK(r.Owner), Hash(r.IdempotencyKey))
		if gerr != nil || !ok {
			return Request{}, false, fmt.Errorf("approver store: idempotency row vanished: %v", gerr)
		}
		var p struct {
			RequestID     string `json:"request_id"`
			PayloadSHA256 string `json:"payload_sha256"`
		}
		if err := json.Unmarshal(it.Data, &p); err != nil {
			return Request{}, false, err
		}
		if p.PayloadSHA256 != r.PayloadSHA256 {
			return Request{}, false, ErrIdempotencyReuse
		}
		existing, err := s.GetRequest(ctx, p.RequestID)
		return existing, false, err
	case errors.As(err, &ce):
		return Request{}, false, ErrConflict
	}
	return Request{}, false, err
}

// ---- sign-in slots ----

// Open sign-in caps. A sign-in request is created before anyone has proven who
// they are, so its creation claims one of MaxOpenSignIns slots for the owner
// and one of MaxOpenSignInsPerClient for its application, in the same
// transaction as the request. A slot is free again once the request that holds
// it has expired, decided or not, so the caps bound how many sign-ins can be
// created per request lifetime.
const (
	MaxOpenSignIns          = 20
	MaxOpenSignInsPerClient = 5
)

// ErrSignInsFull is returned by CreateSignIn when a cap is reached.
var ErrSignInsFull = errors.New("approver store: too many sign-ins are open")

var errSlotTaken = errors.New("approver store: sign-in slot taken concurrently")

type signInSlot struct {
	RequestID string    `json:"request_id"`
	Expires   time.Time `json:"expires"`
}

func slotPK(owner, scope string) string { return "SIGNIN#" + owner + "#" + scope }

// claimSlot returns a conditional write that claims a free slot in pk for r:
// one never used (absent) or one whose request has expired (same version).
func (s *Store) claimSlot(ctx context.Context, pk string, n int, r Request) (estore.Op, bool, error) {
	data := encode(signInSlot{RequestID: r.ID, Expires: r.Expires})
	for i := range n {
		sk := fmt.Sprint(i)
		it, ok, err := s.b.Get(ctx, pk, sk)
		if err != nil {
			return estore.Op{}, false, err
		}
		item := estore.Item{PK: pk, SK: sk, Data: data, TTL: r.Expires.Add(time.Hour)}
		if !ok {
			return estore.Op{Kind: estore.OpPut, Item: item, Cond: estore.Cond{Kind: estore.CondAbsent}}, true, nil
		}
		var sl signInSlot
		if json.Unmarshal(it.Data, &sl) != nil || !s.now().Before(sl.Expires) {
			item.Ver = it.Ver + 1
			return estore.Op{Kind: estore.OpPut, Item: item, Cond: estore.Cond{Kind: estore.CondVer, Ver: it.Ver}}, true, nil
		}
	}
	return estore.Op{}, false, nil
}

// mustClaim is claimSlot with a full set reported as ErrSignInsFull.
func (s *Store) mustClaim(ctx context.Context, pk string, n int, r Request) (estore.Op, error) {
	op, ok, err := s.claimSlot(ctx, pk, n, r)
	if err == nil && !ok {
		err = ErrSignInsFull
	}
	return op, err
}

// CreateSignIn is CreateRequest for a dashboard-session request, bounded by
// the open sign-in caps. Concurrent creators cannot both take the last slot:
// the slot write is conditional and in the request's transaction. A replay of
// an idempotency key already used takes no slot.
func (s *Store) CreateSignIn(ctx context.Context, r Request, preview []byte) (Request, bool, error) {
	for range 10 {
		if _, ok, err := s.b.Get(ctx, idemPK(r.Owner), Hash(r.IdempotencyKey)); err != nil {
			return Request{}, false, err
		} else if ok {
			return s.CreateRequest(ctx, r, preview)
		}
		all, err := s.mustClaim(ctx, slotPK(r.Owner, "all"), MaxOpenSignIns, r)
		if err != nil {
			return Request{}, false, err
		}
		one, err := s.mustClaim(ctx, slotPK(r.Owner, "client#"+r.ClientID), MaxOpenSignInsPerClient, r)
		if err != nil {
			return Request{}, false, err
		}
		got, created, err := s.create(ctx, r, preview, []estore.Op{all, one})
		if errors.Is(err, errSlotTaken) {
			continue
		}
		return got, created, err
	}
	return Request{}, false, fmt.Errorf("%w: too much contention for sign-in slots", ErrConflict)
}

// GetRequest loads a request. It does not apply expiry; see Fresh.
func (s *Store) GetRequest(ctx context.Context, id string) (Request, error) {
	l, err := s.load(ctx, id)
	return l.req, err
}

// Fresh loads a request and, if it is pending past its expiry, moves it to
// expired and deletes its preview first. Reads and decisions call it, so an
// expired request is never decided even if no sweep has run.
func (s *Store) Fresh(ctx context.Context, id string, now time.Time) (Request, error) {
	var out Request
	err := retry(func() (bool, error) {
		l, err := s.load(ctx, id)
		if err != nil {
			return false, err
		}
		out = l.req
		if l.req.Status != StatusPending || now.Before(l.req.Expires) {
			return true, nil
		}
		next := l.req
		next.Status = StatusExpired
		err = s.b.Transact(ctx, s.withSide(next, l.putOp(next), previewDelete(id)))
		if lost(err) {
			return false, nil
		}
		if err == nil {
			out = next
		}
		return true, err
	})
	return out, err
}

// Preview opens the request's sealed preview. ErrNotFound once it is deleted.
func (s *Store) Preview(ctx context.Context, r Request) ([]byte, error) {
	it, ok, err := s.b.Get(ctx, reqPK(r.ID), previewSK)
	if err != nil {
		return nil, err
	}
	if !ok || (!it.TTL.IsZero() && !s.now().Before(it.TTL)) {
		return nil, ErrNotFound
	}
	return s.seal.Open(ctx, it.Data, previewCtx(r.Owner, r.ID))
}

// HasPreview reports whether the preview row still exists.
func (s *Store) HasPreview(ctx context.Context, id string) (bool, error) {
	_, ok, err := s.b.Get(ctx, reqPK(id), previewSK)
	return ok, err
}

// mutate applies fn to the fresh request in a version-checked write. fn
// returns the next state and any extra ops (they must not touch the request
// row); a returned error aborts without writing.
func (s *Store) mutate(ctx context.Context, id string, fn func(Request) (Request, []estore.Op, error)) (Request, error) {
	var out Request
	err := retry(func() (bool, error) {
		l, err := s.load(ctx, id)
		if err != nil {
			return false, err
		}
		next, extra, err := fn(l.req)
		if err != nil {
			out = l.req
			return true, err
		}
		err = s.b.Transact(ctx, s.withSide(next, append([]estore.Op{l.putOp(next)}, extra...)...))
		if lost(err) {
			return false, nil
		}
		out = next
		return true, err
	})
	if errors.Is(err, errNoWrite) {
		return out, nil
	}
	return out, err
}

func pendingOnly(r Request, now time.Time) error {
	if r.Status == StatusPending && !now.Before(r.Expires) {
		return ErrExpired
	}
	if r.Status != StatusPending {
		return fmt.Errorf("%w: request is %s", ErrInvalidTransition, r.Status)
	}
	return nil
}

// Approve moves pending to approved. needFrom requires the recorded FROM confirmation
// (checked inside the same conditional write that approves). sign builds the
// receipt for the request as it will be stored.
func (s *Store) Approve(ctx context.Context, id string, now time.Time, needFrom bool, sign func(Request) (receipt.Receipt, error)) (Request, error) {
	return s.mutate(ctx, id, func(r Request) (Request, []estore.Op, error) {
		if err := pendingOnly(r, now); err != nil {
			return r, nil, err
		}
		if needFrom && r.FromConfirmedAt == nil {
			return r, nil, ErrNeedsFromConfirm
		}
		t := now.UTC()
		r.Status, r.ApprovedAt = StatusApproved, &t
		rc, err := sign(r)
		if err != nil {
			return r, nil, err
		}
		r.Receipt, r.ApprovalExpires = &rc, &rc.Body.ExpiresAt
		return r, nil, nil
	})
}

// Deny moves pending to denied and deletes the preview in the same write.
func (s *Store) Deny(ctx context.Context, id string, now time.Time) (Request, error) {
	return s.mutate(ctx, id, func(r Request) (Request, []estore.Op, error) {
		if err := pendingOnly(r, now); err != nil {
			return r, nil, err
		}
		t := now.UTC()
		r.Status, r.DeniedAt = StatusDenied, &t
		return r, []estore.Op{previewDelete(id)}, nil
	})
}

// Consume moves approved to consumed and deletes the preview. The same
// non-empty claimant calling again gets the consumed request back (idempotent);
// any other second call is ErrAlreadyConsumed. A receipt past its expiry cannot
// be consumed.
func (s *Store) Consume(ctx context.Context, id, claimant string, now time.Time) (Request, error) {
	return s.mutate(ctx, id, func(r Request) (Request, []estore.Op, error) {
		switch r.Status {
		case StatusConsumed:
			if claimant != "" && r.Claimant == claimant {
				return r, nil, errNoWrite
			}
			return r, nil, ErrAlreadyConsumed
		case StatusApproved:
		default:
			return r, nil, fmt.Errorf("%w: request is %s", ErrInvalidTransition, r.Status)
		}
		if r.ApprovalExpires != nil && !now.Before(*r.ApprovalExpires) {
			return r, nil, ErrExpired
		}
		if r.Receipt == nil && r.BatchID == "" {
			return r, nil, fmt.Errorf("%w: no receipt", ErrInvalidTransition)
		}
		t := now.UTC()
		r.Status, r.ConsumedAt, r.Claimant = StatusConsumed, &t, claimant
		return r, []estore.Op{previewDelete(id)}, nil
	})
}

// errNoWrite makes mutate return the loaded request without error or write.
var errNoWrite = errors.New("no write")

// ApproveBatch approves a batch and its kept items, and denies its dropped
// items, in one transaction. final is the batch request as it will be stored
// (rewritten payload and hash); sign receives it. Dropped items must be pending
// and are denied with their previews deleted; kept items become approved and
// carry no receipt of their own.
func (s *Store) ApproveBatch(ctx context.Context, id string, now time.Time, kept, dropped []string, rewrite func(Request) (payload []byte, sha string, err error), sign func(Request) (receipt.Receipt, error)) (Request, error) {
	var out Request
	err := retry(func() (bool, error) {
		l, err := s.load(ctx, id)
		if err != nil {
			return false, err
		}
		b := l.req
		if err := pendingOnly(b, now); err != nil {
			out = b
			return true, err
		}
		if b.FromConfirmedAt == nil {
			out = b
			return true, ErrNeedsFromConfirm
		}
		t := now.UTC()
		b.Status, b.ApprovedAt = StatusApproved, &t
		payload, sha, err := rewrite(b)
		if err != nil {
			return true, err
		}
		b.PayloadSHA256 = sha
		// The approved list is sealed into the batch's history content row,
		// keeping the preview it already had; the request row holds none of it.
		preview, perr := s.currentPreview(ctx, b)
		if perr != nil {
			return true, perr
		}
		b.Payload = nil
		contentOp, err := s.contentOp(ctx, b, payload, preview)
		if err != nil {
			return true, err
		}
		rc, err := sign(b)
		if err != nil {
			return true, err
		}
		b.Receipt, b.ApprovalExpires = &rc, &rc.Body.ExpiresAt
		ops := []estore.Op{l.putOp(b), contentOp}
		ops = append(ops, s.sideOps(b)...)
		for _, group := range []struct {
			ids  []string
			keep bool
		}{{kept, true}, {dropped, false}} {
			for _, cid := range group.ids {
				c, err := s.load(ctx, cid)
				if err != nil {
					return true, fmt.Errorf("batch item %s: %w", cid, err)
				}
				if err := pendingOnly(c.req, now); err != nil {
					return true, fmt.Errorf("batch item %s: %w", cid, err)
				}
				next := c.req
				next.BatchID = id
				if group.keep {
					next.Status, next.ApprovedAt, next.ApprovalExpires = StatusApproved, &t, &rc.Body.ExpiresAt
					ops = append(ops, c.putOp(next))
				} else {
					next.Status, next.DeniedAt = StatusDenied, &t
					ops = append(ops, c.putOp(next), previewDelete(cid))
				}
				ops = append(ops, s.sideOps(next)...)
			}
		}
		ops = append(ops, s.verOp(b.Owner))
		if len(ops) > maxTransactOps {
			return true, ErrBatchTooLarge
		}
		err = s.b.Transact(ctx, ops)
		if lost(err) {
			return false, nil
		}
		out = b
		return true, err
	})
	return out, err
}

// currentPreview returns the preview to carry into a rewritten content row: the
// one already sealed there, else the live preview row of a legacy request.
func (s *Store) currentPreview(ctx context.Context, r Request) ([]byte, error) {
	if c, err := s.loadContent(ctx, r); err == nil {
		return c.preview(), nil
	} else if !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	it, ok, err := s.b.Get(ctx, reqPK(r.ID), previewSK)
	if err != nil || !ok || !s.live(it) {
		return nil, err
	}
	return s.seal.Open(ctx, it.Data, previewCtx(r.Owner, r.ID))
}

// ListOpen returns the owner's pending and approved requests, oldest first. It
// reads the strongly consistent owner queue and adds anything only the sparse
// index knows (a legacy row not yet migrated), after confirming that row is
// still open, because the index may lag a change. The rows carry no content;
// Hydrate fills it.
func (s *Store) ListOpen(ctx context.Context, owner string) ([]Request, error) {
	out, err := s.ListOwnerQueue(ctx, owner)
	if err != nil {
		return nil, err
	}
	have := make(map[string]bool, len(out))
	for _, r := range out {
		have[r.ID] = true
	}
	items, err := s.b.QueryIndex(ctx, openKey(owner))
	if err != nil {
		return nil, err
	}
	for _, it := range items {
		if it.SK != metaSK {
			continue
		}
		var r Request
		if err := json.Unmarshal(it.Data, &r); err != nil {
			return nil, err
		}
		if have[r.ID] {
			continue
		}
		cur, err := s.GetRequest(ctx, r.ID)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				continue
			}
			return nil, err
		}
		if cur.Open() {
			out = append(out, stripped(cur))
		}
	}
	slices.SortStableFunc(out, func(a, b Request) int { return a.Created.Compare(b.Created) })
	return out, nil
}

// SweepResult counts what Sweep did.
type SweepResult struct {
	Expired         int // pending requests moved to expired
	PreviewsDeleted int // previews removed from approved requests whose receipt lapsed
}

// Sweep expires overdue pending requests and deletes their previews. It also
// deletes the preview of an approved request whose receipt has lapsed, since
// nothing can consume it any more.
func (s *Store) Sweep(ctx context.Context, owner string, now time.Time) (SweepResult, error) {
	open, err := s.ListOpen(ctx, owner)
	if err != nil {
		return SweepResult{}, err
	}
	var res SweepResult
	for _, r := range open {
		switch {
		case r.Status == StatusPending && !now.Before(r.Expires):
			got, err := s.Fresh(ctx, r.ID, now)
			if err != nil {
				return res, err
			}
			if got.Status == StatusExpired {
				res.Expired++
			}
		case r.Status == StatusApproved && r.ApprovalExpires != nil && !now.Before(*r.ApprovalExpires):
			if ok, err := s.HasPreview(ctx, r.ID); err != nil {
				return res, err
			} else if ok {
				if err := s.b.Transact(ctx, []estore.Op{previewDelete(r.ID)}); err != nil {
					return res, err
				}
				res.PreviewsDeleted++
			}
			// Approved, never consumed, receipt lapsed: authorized -> expired.
			// The approver knows this itself, so it records the outcome (seq 0,
			// before any ledger row) and a later sent or failed report outranks it.
			if r.Outcome == "" {
				if _, err := s.ApplyOutcome(ctx, r.ID, OutcomeReport{State: OutcomeExpired, Seq: 0, Reason: "receipt_lapsed"}, now); err != nil && !errors.Is(err, ErrInvalidTransition) {
					return res, err
				}
			}
		}
	}
	return res, nil
}

// ---- challenges ----

// PutChallengeConfirmingFrom stores an approve challenge and records the FROM
// confirmation of the request it is for in one Transact (D7): both happen or
// neither does. check runs against the request as it is inside that write and
// aborts it with its own error, so a request that changed since it was shown
// is never confirmed. The first confirmation wins; a repeat keeps its time.
func (s *Store) PutChallengeConfirmingFrom(ctx context.Context, c Challenge, now time.Time, check func(Request) error) (Request, error) {
	return s.mutate(ctx, c.RequestID, func(r Request) (Request, []estore.Op, error) {
		if err := pendingOnly(r, now); err != nil {
			return r, nil, err
		}
		if err := check(r); err != nil {
			return r, nil, err
		}
		if r.FromConfirmedAt == nil {
			t := now.UTC()
			r.FromConfirmedAt = &t
		}
		put := estore.Op{
			Kind: estore.OpPut, Item: estore.Item{PK: chalPK(c.Hash), SK: metaSK, Data: encode(c), TTL: c.Expires.Add(time.Minute)},
			Cond: estore.Cond{Kind: estore.CondAbsent},
		}
		return r, []estore.Op{put}, nil
	})
}

func chalPK(hash string) string { return "CHAL#" + hash }

// PutChallenge stores a ceremony challenge under the hash of its value.
func (s *Store) PutChallenge(ctx context.Context, c Challenge) error {
	err := s.b.Transact(ctx, []estore.Op{{
		Kind: estore.OpPut, Item: estore.Item{PK: chalPK(c.Hash), SK: metaSK, Data: encode(c), TTL: c.Expires.Add(time.Minute)},
		Cond: estore.Cond{Kind: estore.CondAbsent},
	}})
	if lost(err) {
		return ErrConflict
	}
	return err
}

// TakeChallenge deletes the challenge with a conditional delete and returns
// it. Of two concurrent takes exactly one succeeds; the other, a replay, and an
// expired challenge all get ErrNotFound (an expired one is deleted too).
func (s *Store) TakeChallenge(ctx context.Context, hash string, now time.Time) (Challenge, error) {
	it, ok, err := s.b.Get(ctx, chalPK(hash), metaSK)
	if err != nil {
		return Challenge{}, err
	}
	if !ok {
		return Challenge{}, ErrNotFound
	}
	err = s.b.Transact(ctx, []estore.Op{{Kind: estore.OpDelete, Item: estore.Item{PK: it.PK, SK: it.SK}, Cond: estore.Cond{Kind: estore.CondVer, Ver: it.Ver}}})
	if lost(err) {
		return Challenge{}, ErrNotFound
	}
	if err != nil {
		return Challenge{}, err
	}
	var c Challenge
	if err := json.Unmarshal(it.Data, &c); err != nil {
		return Challenge{}, err
	}
	if !now.Before(c.Expires) {
		return Challenge{}, ErrNotFound
	}
	return c, nil
}

// ---- credentials ----

func credPK(owner string) string { return "CRED#" + owner }

// ListCredentials returns the owner's passkeys.
func (s *Store) ListCredentials(ctx context.Context, owner string) ([]Credential, error) {
	items, err := s.b.Query(ctx, credPK(owner), "")
	if err != nil {
		return nil, err
	}
	out := make([]Credential, 0, len(items))
	for _, it := range items {
		var c Credential
		if err := json.Unmarshal(it.Data, &c); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

// UpdateCredential rewrites a stored credential's data (sign counter).
func (s *Store) UpdateCredential(ctx context.Context, owner, id string, data json.RawMessage) error {
	it, ok, err := s.b.Get(ctx, credPK(owner), id)
	if err != nil {
		return err
	}
	if !ok {
		return ErrNotFound
	}
	var c Credential
	if err := json.Unmarshal(it.Data, &c); err != nil {
		return err
	}
	c.Data = data
	it.Data, it.Ver = encode(c), it.Ver+1
	err = s.b.Transact(ctx, []estore.Op{{Kind: estore.OpPut, Item: it, Cond: estore.Cond{Kind: estore.CondVer, Ver: it.Ver - 1}}})
	if lost(err) {
		return ErrConflict
	}
	return err
}

// ---- enrollment tokens ----

func enrollPK(hash string) string { return "ENROLL#" + hash }

// CreateEnrollToken stores a token's hash with its owner and expiry.
func (s *Store) CreateEnrollToken(ctx context.Context, t EnrollToken) error {
	return s.b.Transact(ctx, []estore.Op{{
		Kind: estore.OpPut, Item: estore.Item{PK: enrollPK(t.Hash), SK: metaSK, Data: encode(t), TTL: t.Expires.Add(time.Minute)},
		Cond: estore.Cond{Kind: estore.CondAbsent},
	}})
}

// PeekEnrollToken returns a live token without consuming it. ErrNotFound if
// absent or expired.
func (s *Store) PeekEnrollToken(ctx context.Context, hash string, now time.Time) (EnrollToken, error) {
	t, _, err := s.enroll(ctx, hash, now)
	return t, err
}

func (s *Store) enroll(ctx context.Context, hash string, now time.Time) (EnrollToken, estore.Item, error) {
	it, ok, err := s.b.Get(ctx, enrollPK(hash), metaSK)
	if err != nil {
		return EnrollToken{}, it, err
	}
	if !ok {
		return EnrollToken{}, it, ErrNotFound
	}
	var t EnrollToken
	if err := json.Unmarshal(it.Data, &t); err != nil {
		return EnrollToken{}, it, err
	}
	if !now.Before(t.Expires) {
		return EnrollToken{}, it, ErrNotFound
	}
	return t, it, nil
}

// RedeemEnrollToken consumes the token and stores the credential in one
// transaction: the delete is conditional on the token's version and the
// credential write on its absence, so a token works exactly once.
func (s *Store) RedeemEnrollToken(ctx context.Context, hash string, now time.Time, cred Credential) error {
	t, it, err := s.enroll(ctx, hash, now)
	if err != nil {
		return err
	}
	if cred.Owner != t.Owner {
		return ErrInvalidTransition
	}
	err = s.b.Transact(ctx, []estore.Op{
		{Kind: estore.OpDelete, Item: estore.Item{PK: it.PK, SK: it.SK}, Cond: estore.Cond{Kind: estore.CondVer, Ver: it.Ver}},
		{Kind: estore.OpPut, Item: estore.Item{PK: credPK(cred.Owner), SK: cred.ID, Data: encode(cred)}, Cond: estore.Cond{Kind: estore.CondAbsent}},
	})
	if lost(err) {
		return ErrNotFound
	}
	return err
}
