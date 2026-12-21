// Package sendflow is moose-email's approved-send engine: it snapshots a draft,
// asks the approver for a passkey approval on the exact bytes, and later sends
// those stored bytes once, and only once, after the approval's receipt verifies.
//
// A send request runs in this order (Phase 14):
//
//	request  normalize to one plain-text part, read the draft's RFC822 (at most
//	         256 KB), seal the bytes with the account's envelope, parse the
//	         preview from those same bytes, check from_address, send_enabled,
//	         soft flags, the hourly cap and the kill switch, then create the
//	         approver request keyed by sha256(account, draft, rfc822 sha).
//	dispatch verify the receipt against the stored request, recheck the kill
//	         switch and the account, claim the send ledger row and an hourly cap
//	         slot in one transaction, consume the approval, and, only when
//	         email.send.live is true, call messages.send with the stored bytes.
//
// The ledger row moves claimed, dispatching, then one of sent, failed, unknown
// or would_send, each step a conditional write on the previous state, so a
// retry, a concurrent call or a crash can never send twice.
//
// Providers with Capabilities.NativeDraftSend (Microsoft Graph) send a staging
// draft the provider re-serialises, so the guarantee is a semantic match plus
// verify rather than byte-exact. The row first records the staging id, then the
// send intent, then moves to submitted; the Sent copy is found by that id and
// compared to the approval, ending in sent or sent_mismatch. See
// dispatch_native.go.
package sendflow

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/change-fabric/moose/internal/accounts/accountspage"
	"log/slog"
	"net"
	"net/mail"
	"sort"
	"strings"
	"time"

	"github.com/change-fabric/moose/internal/accounts/envelope"
	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/approver/api"
	"github.com/change-fabric/moose/internal/email/mailmsg"
	"github.com/change-fabric/moose/internal/email/outbox"
	"github.com/change-fabric/moose/internal/email/provider"
)

// Approver is the part of the approver's service API the engine uses. The HMAC
// client in internal/approver/api implements it.
type Approver interface {
	Create(ctx context.Context, in api.CreateBody) (resp api.CreateResponse, created bool, err error)
	Status(ctx context.Context, id string) (api.StatusResponse, error)
	Consume(ctx context.Context, id, claimant string) (api.StatusResponse, error)
}

// Providers builds the mailbox provider for a stored account.
type Providers interface {
	Provider(ctx context.Context, a store.Account) (provider.Provider, error)
}

// Defaults for the timing knobs on Service.
const (
	DefaultDispatchTimeout = 20 * time.Second
	DefaultStaleAfter      = 90 * time.Second
	DefaultBatchBudget     = 18 * time.Second
	maxSenderLookups       = 10
	toolSendStatus         = "email_send_status"
	manyRecipients         = 10
	maxRequestAttempts     = 5
)

// Service is the send engine. Its zero fields take defaults except Store,
// Seal, Approver and Providers, which are required.
type Service struct {
	Store     store.Store
	Seal      envelope.Sealer
	Approver  Approver
	Providers Providers
	// ReceiptKey is the pinned PEM public key receipts are verified against.
	ReceiptKey []byte
	// RPID is the relying party id every receipt must carry.
	RPID string
	// Outbox pushes ledger outcomes to the approver (A8). Nil queues them only;
	// the sweeper pushes them later.
	Outbox *outbox.Runner
	// Live is email.send.live. While false, a fully approved send ends in
	// would_send and nothing leaves moose.
	Live bool
	// AccountsURL links the accounts page in errors; empty names it in words.
	AccountsURL string
	Now         func() time.Time
	Log         *slog.Logger
	// SweepReserve is the time SweepSends leaves before the context deadline
	// (DefaultSweepReserve when zero), so a backlog cannot starve the steps
	// that run after it in the same invocation.
	SweepReserve time.Duration
	// DispatchTimeout bounds the provider call. A ledger row left in
	// dispatching for StaleAfter is judged to belong to a crashed call and
	// becomes unknown.
	DispatchTimeout time.Duration
	StaleAfter      time.Duration
	// BatchBudget is how long one status call spends dispatching a batch's
	// items before it returns and leaves the rest for the next call.
	BatchBudget time.Duration
	// ReconcileGap is the wait between looks for the Sent copy of a native
	// draft-send once the quick looks have missed (default 2 minutes; a smaller
	// value also caps the quick gaps), and ReconcileWindow how long an unresolved
	// send is looked for before it is surfaced to the owner (default 24 hours).
	ReconcileGap    time.Duration
	ReconcileWindow time.Duration
	// Sleep waits between the quick looks Execute makes after a native send;
	// nil waits on a timer. Tests advance their clock instead.
	Sleep func(ctx context.Context, d time.Duration) error
	// LeaseTTL is how long a claimed send is leased to one worker before
	// another may take it over (DefaultLeaseTTL when zero). WorkerID names this
	// worker in the lease; it defaults to a random id fixed for the process.
	LeaseTTL time.Duration
	WorkerID string
}

// DefaultLeaseTTL is how long a worker owns a claimed send before a stale
// lease may be taken over. A live lease is never stolen.
const DefaultLeaseTTL = 2 * time.Minute

func (s *Service) leaseTTL() time.Duration {
	if s.LeaseTTL > 0 {
		return s.LeaseTTL
	}
	return DefaultLeaseTTL
}

// processWorker identifies this process, and so one Lambda container, as a
// lease owner.
var processWorker = func() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "w_" + hex.EncodeToString(b[:])
}()

// worker is this Service's lease owner id: WorkerID, else the process's.
func (s *Service) worker() string {
	if s.WorkerID != "" {
		return s.WorkerID
	}
	return processWorker
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func (s *Service) dispatchTimeout() time.Duration {
	if s.DispatchTimeout > 0 {
		return s.DispatchTimeout
	}
	return DefaultDispatchTimeout
}

func (s *Service) staleAfter() time.Duration {
	if s.StaleAfter > 0 {
		return s.StaleAfter
	}
	return DefaultStaleAfter
}

func (s *Service) batchBudget() time.Duration {
	if s.BatchBudget > 0 {
		return s.BatchBudget
	}
	return DefaultBatchBudget
}

func (s *Service) logf(msg string, args ...any) {
	if s.Log != nil {
		s.Log.Warn("sendflow: "+msg, args...)
	}
}

// Error is a refusal with a stable code and a message written for the caller.
type Error struct {
	Code string
	Msg  string
}

func (e *Error) Error() string { return e.Code + ": " + e.Msg }

func errf(code, format string, a ...any) *Error {
	return &Error{Code: code, Msg: fmt.Sprintf(format, a...)}
}

// Error codes.
const (
	CodeInvalid         = "invalid_input"
	CodeFromMismatch    = "from_mismatch"
	CodeSendDisabled    = "send_disabled"
	CodeAccountNotReady = "account_unavailable"
	CodeKillSwitch      = "kill_switch"
	CodeRateLimited     = "rate_limited"
	CodeDraftNotFound   = "draft_not_found"
	CodeDraftTooLarge   = "draft_too_large"
	CodeNotSendable     = "draft_not_sendable"
	CodeBlockedRecip    = "recipient_blocked"
	CodeTooManyNew      = "too_many_new_recipients"
	CodeApprover        = "approver_unavailable"
	CodeNotFound        = "not_found"
	CodeInternal        = "internal"
	CodeReceipt         = "receipt_invalid"
	CodeProvider        = "provider_error"
	// CodeRequestInFlight is retryable: call again.
	CodeRequestInFlight = "request_in_progress"
)

// Item is one draft's send request.
type Item struct {
	RequestID string `json:"request_id"`
	DraftID   string `json:"draft_id"`
	// Status is pending (waiting for the passkey approval) or, when the same
	// draft bytes were requested before, the earlier request's state.
	Status      string         `json:"status"`
	ApprovalURL string         `json:"approval_url,omitempty"`
	ExpiresAt   *time.Time     `json:"expires_at,omitempty"`
	Subject     string         `json:"subject"`
	Recipients  []string       `json:"recipients"`
	SoftFlags   []api.SoftFlag `json:"soft_flags"`
	NewContacts []string       `json:"new_recipients,omitempty"`
	// Note explains an earlier request's state when it is not pending, such
	// as an unknown outcome that must not be sent again blindly.
	Note string `json:"note,omitempty"`
}

// NoteEarlierUnknown answers a repeat of a draft-less message whose earlier
// send has an unknown outcome.
const NoteEarlierUnknown = "An earlier send of this exact message has an unknown outcome: it may have been delivered. moose never sends it again; the owner checks the Sent folder before sending it again."

// RequestIn is what RequestSend needs. DraftIDs are provider draft ids of
// Account's own mailbox. Message is the draft-less alternative, accepted only
// for providers with Capabilities.NoDraft (Proton): moose builds the bytes
// from it once, and those bytes are snapshotted, approved and sent.
type RequestIn struct {
	Account     store.Account
	FromAddress string
	DraftIDs    []string
	Message     *Compose
	// Messages is the draft-less batch: up to api.MaxBatchItems messages, each
	// its own independent email-send request (no batch kind). Creation is best
	// effort and idempotent: each request's key derives from the batch and the
	// message index, so a retry of the same list resumes a partial batch and
	// never duplicates a request. Not with Message or DraftIDs.
	Messages []Compose
}

// Compose is a message to request without a draft: plain text, or HTML with
// Body as its text alternative. From is always the account's address.
type Compose struct {
	To      []string `json:"to,omitempty"`
	Cc      []string `json:"cc,omitempty"`
	Bcc     []string `json:"bcc,omitempty"`
	Subject string   `json:"subject"`
	Body    string   `json:"body"`
	// HTML is optional. mailmsg.Build holds it to the same allow-list as a
	// draft's html and needs Body as the text alternative.
	HTML string `json:"html,omitempty"`
}

// RequestOut is the answer to RequestSend. A batch has its own request and
// approval URL, and Items lists the per-message requests inside it.
type RequestOut struct {
	Status      string `json:"status"`
	RequestID   string `json:"request_id"`
	ApprovalURL string `json:"approval_url,omitempty"`
	Batch       bool   `json:"batch"`
	Items       []Item `json:"items"`
	// Results has one entry per message of RequestIn.Messages, in order.
	Results []MessageResult `json:"results,omitempty"`
}

// Per-entry outcomes of a Messages request.
const (
	ResultCreated = "created"
	ResultFailed  = "failed"
	// StatusPartial is RequestOut.Status when some entries failed.
	StatusPartial = "partial"
)

// MessageResult is one entry of a Messages request. A failed entry created
// nothing; call again with the same list to retry only what is missing.
type MessageResult struct {
	Index  int    `json:"index"`
	Result string `json:"result"`
	Item   *Item  `json:"item,omitempty"`
	Code   string `json:"code,omitempty"`
	Error  string `json:"error,omitempty"`
}

// CheckSendable refuses a send for an account that is not ready: the from
// address must match the account exactly, the account must be ok and have send
// enabled, and the kill switch must be off. It is used at request time and
// again at dispatch.
func (s *Service) CheckSendable(ctx context.Context, a store.Account, from string) *Error {
	if !FromMatches(a, from) {
		return errf(CodeFromMismatch, "from_address %q is not the address of account %s (%s); restate the account's exact address", from, a.ID, a.Address)
	}
	return s.blocked(ctx, a)
}

// FromMatches reports whether from is exactly the account's address. Case is
// ignored, because mailbox addresses are not case sensitive in practice; a
// nickname, display name or any other text never matches.
func FromMatches(a store.Account, from string) bool {
	return strings.TrimSpace(from) != "" && strings.EqualFold(strings.TrimSpace(from), a.Address)
}

// providerOf is the account's provider, Google for a legacy record without one.
func providerOf(a store.Account) string {
	if a.Provider == "" {
		return store.ProviderGoogle
	}
	return a.Provider
}

func (s *Service) blocked(ctx context.Context, a store.Account) *Error {
	switch {
	case a.Status != store.StatusOK:
		return errf(CodeAccountNotReady, "%s is %s; it cannot send until it is reconnected", a.Address, strings.ReplaceAll(a.Status, "_", " "))
	case !a.SendEnabled:
		return errf(CodeSendDisabled, "sending is not enabled for %s; call email_account_enable_send and approve it with your passkey first", a.Address)
	}
	ks, err := s.Store.KillSwitch(ctx)
	if err != nil {
		return errf(CodeInternal, "could not read the send kill switch")
	}
	if ks.On {
		msg := "the send kill switch is on, so nothing is sent"
		if ks.Reason != "" {
			msg += " (" + ks.Reason + ")"
		}
		return errf(CodeKillSwitch, "%s", msg)
	}
	prov := providerOf(a)
	pks, err := s.Store.ProviderKillSwitch(ctx, prov)
	if err != nil {
		return errf(CodeInternal, "could not read the send kill switch")
	}
	if pks.On {
		msg := "the " + prov + " send kill switch is on, so nothing is sent from " + prov + " accounts"
		if pks.Reason != "" {
			msg += " (" + pks.Reason + ")"
		}
		return errf(CodeKillSwitch, "%s", msg)
	}
	return nil
}

// RequestSend creates the approver request for one draft, or one batch of
// drafts from the same account.
func (s *Service) RequestSend(ctx context.Context, in RequestIn) (RequestOut, error) {
	a := in.Account
	switch {
	case in.Messages != nil && (in.Message != nil || len(in.DraftIDs) > 0):
		return RequestOut{}, errf(CodeInvalid, "pass messages, or one message, or draft ids, not a mix")
	case in.Messages != nil && len(in.Messages) == 0:
		return RequestOut{}, errf(CodeInvalid, "messages is empty: list at least one message")
	case len(in.Messages) > api.MaxBatchItems:
		return RequestOut{}, errf(CodeInvalid, "messages holds at most %d messages", api.MaxBatchItems)
	case in.Messages != nil:
	case in.Message != nil && len(in.DraftIDs) > 0:
		return RequestOut{}, errf(CodeInvalid, "pass draft ids or a message, not both")
	case in.Message == nil && len(in.DraftIDs) == 0:
		return RequestOut{}, errf(CodeInvalid, "name the draft to send")
	}
	if len(in.DraftIDs) > api.MaxBatchItems {
		return RequestOut{}, errf(CodeInvalid, "a batch holds at most %d drafts", api.MaxBatchItems)
	}
	if e := s.CheckSendable(ctx, a, in.FromAddress); e != nil {
		return RequestOut{}, e
	}
	// Not a reservation: the cap is still claimed per request at dispatch. This
	// only refuses a batch that could never all be sent this hour.
	if n, err := s.Store.HourlyCount(ctx, a.ID, s.now()); err != nil {
		return RequestOut{}, errf(CodeInternal, "could not read the send counter")
	} else if n >= a.HourlyCap || (in.Messages != nil && n+len(in.Messages)-s.sentInBatch(ctx, a, in.Messages) > a.HourlyCap) {
		return RequestOut{}, errf(CodeRateLimited, "%s has reached its hourly send cap of %d", a.Address, a.HourlyCap)
	}
	p, err := s.Providers.Provider(ctx, a)
	if err != nil {
		return RequestOut{}, errf(CodeProvider, "could not open the mailbox for %s", a.Address)
	}
	noDraft := p.Capabilities().NoDraft
	switch {
	case in.Messages != nil && !noDraft:
		return RequestOut{}, errf(provider.CodeUnsupportedForProvider, "%s sends from drafts: create them with email_create_draft and pass draft ids instead of messages", a.Address)
	case in.Messages != nil:
		return s.requestMessages(ctx, a, p, in.Messages), nil
	case in.Message != nil && !noDraft:
		return RequestOut{}, errf(provider.CodeUnsupportedForProvider, "%s sends from drafts: create one with email_create_draft and pass its draft_id instead of message", a.Address)
	case in.Message == nil && noDraft:
		return RequestOut{}, errf(provider.CodeUnsupportedForProvider, "%s cannot keep drafts: pass message (to, cc, bcc, subject, body) to email_request_send instead of draft ids", a.Address)
	case in.Message != nil:
		it, err := s.requestMessage(ctx, a, p, *in.Message)
		if err != nil {
			return RequestOut{}, err
		}
		return RequestOut{Status: it.Status, RequestID: it.RequestID, ApprovalURL: it.ApprovalURL, Items: []Item{it}}, nil
	}
	seen := map[string]bool{}
	var items []Item
	for _, id := range in.DraftIDs {
		if seen[id] {
			return RequestOut{}, errf(CodeInvalid, "draft %s is listed twice", id)
		}
		seen[id] = true
		it, err := s.requestOne(ctx, a, p, id)
		if err != nil {
			return RequestOut{}, err
		}
		items = append(items, it)
	}
	if len(items) == 1 {
		return RequestOut{Status: items[0].Status, RequestID: items[0].RequestID, ApprovalURL: items[0].ApprovalURL, Items: items}, nil
	}
	return s.requestBatch(ctx, a, items)
}

// batchKey is a hash of every message in the list, in order.
func batchKey(ms []Compose) string {
	h := sha256.New()
	for _, m := range ms {
		h.Write([]byte(composeKey(m) + "\n"))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// sentInBatch counts the entries of a resubmitted list whose request, under
// any attempt key (a denied or expired one is replaced by a later attempt),
// already ended sent, unknown or sent_mismatch (an ambiguous send keeps its cap slot and is never resent), or is claimed or dispatching (the claim took its cap slot and the retry reuses it). They are in HourlyCount, so the cap check must not count
// them again as new capacity needed.
func (s *Service) sentInBatch(ctx context.Context, a store.Account, ms []Compose) int {
	batch, n := batchKey(ms), 0
	for i := range ms {
		for attempt := 0; attempt < maxRequestAttempts; attempt++ {
			prior, err := s.Store.FindApprovalByKey(ctx, idemKey(a.ID, "", fmt.Sprintf("batch:%s:%d", batch, i), attempt))
			if err != nil {
				break
			}
			if row, err := s.Store.GetSend(ctx, prior.ID); err == nil && (row.State == store.SendSent || row.State == store.SendUnknown || row.State == store.SendSentMismatch || row.State == store.SendClaimed || row.State == store.SendDispatching) {
				n++
				break
			}
		}
	}
	return n
}

// requestMessages creates one independent request per message, one at a time
// (each goes through the separate approver service, so the batch is not one
// transaction). Request i is keyed by the batch (a hash of every message) and
// i, so retrying the same list finds the requests already made and creates only
// the missing ones. A failed entry is reported, never fatal to the others; a
// partial batch only shows fewer items to approve.
func (s *Service) requestMessages(ctx context.Context, a store.Account, p provider.Provider, ms []Compose) RequestOut {
	batch := batchKey(ms)
	out := RequestOut{Status: "pending"}
	for i, m := range ms {
		res := MessageResult{Index: i}
		it, err := s.requestMessageKeyed(ctx, a, p, m, fmt.Sprintf("batch:%s:%d", batch, i))
		if err != nil {
			res.Result, res.Code, res.Error = ResultFailed, CodeInternal, "the request failed"
			var e *Error
			if errors.As(err, &e) {
				res.Code, res.Error = e.Code, e.Msg
			}
			out.Status = StatusPartial
		} else {
			res.Result, res.Item = ResultCreated, &it
			out.Items = append(out.Items, it)
		}
		out.Results = append(out.Results, res)
	}
	if len(out.Items) == 0 {
		out.Status = ResultFailed
	}
	return out
}

// requestOne runs steps 1 to 8 of email_request_send for one draft.
func (s *Service) requestOne(ctx context.Context, a store.Account, p provider.Provider, draftID string) (Item, error) {
	raw, err := p.GetDraftRaw(ctx, draftID)
	switch {
	case errors.Is(err, provider.ErrDraftTooLarge):
		return Item{}, errf(CodeDraftTooLarge, "draft %s is larger than %d KB; shorten it", draftID, provider.MaxDraftRaw>>10)
	case errors.Is(err, provider.ErrNotFound):
		return Item{}, errf(CodeDraftNotFound, "draft %s does not exist in %s", draftID, a.Address)
	case errors.Is(err, provider.ErrAuth):
		store.MarkNeedsReauth(ctx, s.Store, a, "provider_auth_failed")
		return Item{}, errf("needs_reauth", "%s needs to be reconnected %s", a.Address, accountspage.At(s.AccountsURL))
	case mailmsg.IsProblem(err):
		return Item{}, errf(CodeNotSendable, "%s", err.Error())
	case err != nil:
		return Item{}, errf(CodeProvider, "the draft could not be read from the mailbox")
	}
	if len(raw) > mailmsg.MaxRaw {
		return Item{}, errf(CodeDraftTooLarge, "draft %s is larger than %d KB; shorten it", draftID, mailmsg.MaxRaw>>10)
	}
	return s.requestRaw(ctx, a, p, draftID, raw, "")
}

// requestMessage builds the message once with mailmsg.Build (From is the
// account's address) and requests those bytes with no draft behind them.
func (s *Service) requestMessage(ctx context.Context, a store.Account, p provider.Provider, m Compose) (Item, error) {
	return s.requestMessageKeyed(ctx, a, p, m, composeKey(m))
}

// requestMessageKeyed is requestMessage with the idempotence key given.
func (s *Service) requestMessageKeyed(ctx context.Context, a store.Account, p provider.Provider, m Compose, key string) (Item, error) {
	msg := mailmsg.Message{From: a.Address, To: m.To, Cc: m.Cc, Bcc: m.Bcc, Subject: m.Subject, Body: m.Body, HTML: m.HTML}
	// The account signature is part of the approved bytes, so the payload
	// hash and the approval page cover it.
	raw, err := mailmsg.Build(mailmsg.WithSignature(msg, a.Signature), s.now())
	if err != nil {
		var pr *mailmsg.Problem
		if errors.As(err, &pr) {
			return Item{}, errf(CodeNotSendable, "%s", pr.Msg)
		}
		return Item{}, errf(CodeNotSendable, "the message could not be built")
	}
	raw, err = withMessageID(raw, a.Address)
	if err != nil {
		return Item{}, errf(CodeInternal, "could not stamp the message id")
	}
	if len(raw) > mailmsg.MaxRaw {
		return Item{}, errf(CodeDraftTooLarge, "the message is larger than %d KB; shorten it", mailmsg.MaxRaw>>10)
	}
	return s.requestRaw(ctx, a, p, "", raw, key)
}

// withMessageID puts a Message-ID header on raw, in the domain of from. A
// draft-less send has no server draft to carry one, and the submission server
// would otherwise pick its own, so the id moose reports and the id in the Sent
// copy would differ.
func withMessageID(raw []byte, from string) ([]byte, error) {
	domain := "moose.invalid"
	if i := strings.LastIndex(from, "@"); i >= 0 && i+1 < len(from) {
		domain = from[i+1:]
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return nil, err
	}
	return append([]byte("Message-ID: <"+hex.EncodeToString(b[:])+"@"+domain+">\r\n"), raw...), nil
}

// composeKey is a canonical hash of the composed fields: addresses trimmed,
// lowercased and sorted per list, subject trimmed, body exact (only CRLF is
// read as LF; html the same), so any edit to the body, whitespace included, is a new message. It keys a
// draft-less request instead of the raw sha, because the bytes carry a Date
// that changes every second: a retry of the same message while its request
// is alive must find that request, not create a second approval.
func composeKey(m Compose) string {
	norm := func(l []string) []string {
		out := make([]string, 0, len(l))
		for _, v := range l {
			if v = strings.ToLower(strings.TrimSpace(v)); v != "" {
				out = append(out, v)
			}
		}
		sort.Strings(out)
		return out
	}
	// HTML is omitted when empty, so a plain-text message keeps the key it had
	// before html existed.
	b, _ := json.Marshal(struct {
		To, Cc, Bcc   []string
		Subject, Body string
		HTML          string `json:",omitempty"`
	}{norm(m.To), norm(m.Cc), norm(m.Bcc), strings.TrimSpace(m.Subject), strings.ReplaceAll(m.Body, "\r\n", "\n"), strings.ReplaceAll(m.HTML, "\r\n", "\n")})
	sum := sha256.Sum256(b)
	return "compose:" + hex.EncodeToString(sum[:])
}

// requestRaw runs the approval steps over raw. draftID is empty for a
// draft-less request: the idempotence key is then over the account and
// keyOverride (composeKey) instead of the raw sha, and no draft notes are
// read. A live earlier request with the same key is returned as is; its
// sealed bytes stand and raw is discarded.
func (s *Service) requestRaw(ctx context.Context, a store.Account, p provider.Provider, draftID string, raw []byte, keyOverride string) (Item, error) {
	parsed, err := mailmsg.ParseSendable(raw)
	if err != nil {
		var pr *mailmsg.Problem
		if errors.As(err, &pr) {
			return Item{}, errf(CodeNotSendable, "%s", pr.Msg)
		}
		return Item{}, errf(CodeNotSendable, "the draft could not be read")
	}
	if !strings.EqualFold(parsed.From.Address, a.Address) {
		return Item{}, errf(CodeFromMismatch, "the draft's From header (%s) is not the account's address (%s); update the draft", parsed.From.Address, a.Address)
	}
	sum := sha256.Sum256(raw)
	rawSHA := hex.EncodeToString(sum[:])
	var meta store.DraftMeta
	if draftID != "" {
		meta, err = s.Store.GetDraftMeta(ctx, a.ID, draftID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return Item{}, errf(CodeInternal, "could not read the draft notes")
		}
	}

	recips := parsed.Recipients()
	flags, trustChanges, err := s.policy(ctx, a, p, parsed, recips, meta)
	if err != nil {
		return Item{}, err
	}
	payload := api.EmailSendPayload{
		Owner: a.Owner, AccountID: a.ID, FromAddress: a.Address, DraftID: draftID, RFC822SHA256: rawSHA,
		Recipients: recips, SoftFlags: flags, TrustChanges: trustChanges,
	}
	canon, err := canonicalOf(payload)
	if err != nil {
		return Item{}, errf(CodeInternal, "could not encode the request")
	}
	wantSHA := api.SHA256(canon)
	preview, err := s.preview(ctx, a, parsed, "Send this message", p.Capabilities().NativeDraftSend)
	if err != nil {
		return Item{}, err
	}
	rawPreview, _ := json.Marshal(preview)

	for attempt := 0; attempt < maxRequestAttempts; attempt++ {
		keySHA := rawSHA
		if keyOverride != "" {
			keySHA = keyOverride
		}
		key := idemKey(a.ID, draftID, keySHA, attempt)
		base := Item{DraftID: draftID, Subject: parsed.Subject, Recipients: recips, SoftFlags: flags}
		// The same draft bytes may have been requested before. Reuse that
		// request while it is alive, whatever the recipients' trust has become
		// since; a denied or expired one needs a fresh key.
		if prior, err := s.Store.FindApprovalByKey(ctx, key); err == nil {
			state, dead := s.earlier(ctx, prior)
			// A draft-less message has no new draft id to start over with,
			// so a definite refusal (failed) or a dry run (would_send) ends
			// the earlier request and the same message gets a new approval.
			// sent and unknown, where the message may have gone out, never do.
			if keyOverride != "" && (state == store.SendFailed || state == store.SendWouldSend) {
				dead = true
			}
			if dead {
				continue
			}
			base.RequestID, base.Status = prior.ID, state
			if state == store.SendUnknown {
				base.Note = NoteEarlierUnknown
			}
			if state == "pending" || state == "approved" {
				base.ApprovalURL = prior.ApprovalURL
				exp := prior.Expires
				base.ExpiresAt = &exp
			}
			return base, nil
		} else if !errors.Is(err, store.ErrNotFound) {
			return Item{}, errf(CodeInternal, "could not look up earlier requests")
		}
		resp, created, err := s.Approver.Create(ctx, api.CreateBody{IdempotencyKey: key, Kind: api.KindEmailSend, Payload: canon, Preview: rawPreview})
		var ae *api.Error
		if errors.As(err, &ae) && ae.Code == "idempotency_conflict" {
			if keyOverride != "" {
				// A draft-less message fails closed: the conflicting request
				// is an overlapping call still being saved (or one moose never
				// saved), and a new attempt key would make a second approval.
				return Item{}, errf(CodeRequestInFlight, "a request for this message is being created, or its earlier request is not saved yet: call again")
			}
			continue // the approver holds this key for a request moose never recorded
		}
		if err != nil {
			s.logf("create request", "err", err.Error())
			return Item{}, errf(CodeApprover, "the approval service could not create the request: %s", describe(err))
		}
		if resp.PayloadSHA256 != wantSHA {
			return Item{}, errf(CodeInternal, "the approver hashed a different payload than moose sent")
		}
		item := base
		item.RequestID, item.Status, item.ApprovalURL, item.ExpiresAt = resp.RequestID, "pending", resp.ApprovalURL, &resp.ExpiresAt
		for _, c := range trustChanges {
			item.NewContacts = append(item.NewContacts, c.Address)
		}
		snapshot, err := s.Seal.Seal(ctx, raw, envelope.Context{Owner: a.Owner, AccountID: a.ID})
		if err != nil {
			return Item{}, errf(CodeInternal, "could not seal the message snapshot")
		}
		_, _, err = s.Store.CreateApproval(ctx, store.Approval{
			ID: resp.RequestID, Owner: a.Owner, Kind: store.KindEmailSend, AccountID: a.ID, IdempotencyKey: key,
			PayloadSHA256: wantSHA, Payload: canon, ApprovalURL: resp.ApprovalURL, DraftID: draftID, RFC822SHA256: rawSHA,
			Snapshot: snapshot, ThreadID: meta.ThreadID, Status: store.ApprovalPending, Created: s.now(), Expires: resp.ExpiresAt,
		}, s.now())
		if err != nil && !errors.Is(err, store.ErrConflict) {
			return Item{}, errf(CodeInternal, "could not record the request")
		}
		if created {
			s.audit(ctx, a, "email_request_send", resp.RequestID, recips, rawSHA, "requested")
		}
		return item, nil
	}
	return Item{}, errf(CodeInternal, "too many earlier requests for this draft were denied or expired; edit the draft and try again")
}

// earlier classifies a request moose already holds for this key: its current
// state, and whether it is dead (denied or expired) so a new request is needed.
func (s *Service) earlier(ctx context.Context, prior store.Approval) (state string, dead bool) {
	if row, err := s.Store.GetSend(ctx, prior.ID); err == nil {
		return row.State, false
	}
	switch prior.Status {
	case store.ApprovalDenied, store.ApprovalExpired:
		return prior.Status, true
	}
	st, err := s.Approver.Status(ctx, prior.ID)
	if err != nil {
		return "pending", false
	}
	switch st.Status {
	case "denied", "expired":
		return st.Status, true
	case "pending":
		if !s.now().Before(prior.Expires) {
			return "expired", true
		}
	}
	return st.Status, false
}

func idemKey(accountID, draftID, rawSHA string, attempt int) string {
	s := accountID + "\x00" + draftID + "\x00" + rawSHA
	if attempt > 0 {
		s += fmt.Sprintf("\x00attempt-%d", attempt)
	}
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func describe(err error) string {
	var ae *api.Error
	if errors.As(err, &ae) && ae.Message != "" {
		return ae.Message
	}
	return "it did not answer"
}

func canonicalOf(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return api.Canonical(b)
}

// policy evaluates the recipient rules: blocked recipients are refused, and new
// recipients, external domains, bcc, large recipient lists and a reply from a
// different account become soft flags the approver shows. Every new recipient
// also becomes a trust change enrolled by the approval.
func (s *Service) policy(ctx context.Context, a store.Account, p provider.Provider, m mailmsg.Parsed, recips []string, meta store.DraftMeta) ([]api.SoftFlag, []api.TrustChange, error) {
	flags := []api.SoftFlag{}
	changes := []api.TrustChange{}
	own := domainOf(a.Address)
	bcc := map[string]bool{}
	for _, b := range m.Bcc {
		bcc[strings.ToLower(b.Address)] = true
	}
	lookups := 0
	for _, addr := range recips {
		if strings.EqualFold(addr, a.Address) {
			continue
		}
		trust, err := s.trustOf(ctx, a, p, addr, &lookups)
		if errors.Is(err, errSentLookup) {
			return nil, nil, errf(CodeProvider, "could not check whether %s has written to %s before; try again", a.Address, addr)
		}
		if err != nil {
			return nil, nil, errf(CodeInternal, "could not read the contact list")
		}
		switch trust {
		case store.TrustBlocked:
			return nil, nil, errf(CodeBlockedRecip, "%s is blocked for %s; remove them from the draft", addr, a.Address)
		case store.TrustNew:
			flags = append(flags, api.SoftFlag{Flag: "new_recipient", Address: addr})
			changes = append(changes, api.TrustChange{Address: addr, To: "trusted"})
		}
		if domainOf(addr) != own {
			flags = append(flags, api.SoftFlag{Flag: "external_domain", Address: addr})
		}
		if bcc[addr] {
			flags = append(flags, api.SoftFlag{Flag: "bcc", Address: addr})
		}
	}
	// Enrollment applies every trust change in one contact batch, which holds
	// at most store.MaxContactBatch; a larger send could never enroll.
	if len(changes) > store.MaxContactBatch {
		return nil, nil, errf(CodeTooManyNew, "this send would add %d new trusted contacts; the limit is %d. Trust some first from Contacts, or split the send.", len(changes), store.MaxContactBatch)
	}
	if len(recips) > manyRecipients {
		flags = append(flags, api.SoftFlag{Flag: "many_recipients"})
	}
	if meta.ReplyAccountID != "" && meta.ReplyAccountID != a.ID {
		flags = append(flags, api.SoftFlag{Flag: "reply_account_differs"})
	}
	return flags, changes, nil
}

func domainOf(addr string) string {
	if i := strings.LastIndex(addr, "@"); i >= 0 {
		return strings.ToLower(addr[i+1:])
	}
	return ""
}

// errSentLookup marks a transient Sent search failure in trustOf.
var errSentLookup = errors.New("sent lookup failed")

// trustOf is the recipient's trust in this account (contacts are per account).
// An address with no contact row is known when the account has written to it
// before (one Sent search, at most maxSenderLookups per request), else new.
// A transient search failure (see transient) is an error wrapping
// errSentLookup, so the request is refused for a retry rather than calling an
// address the account may know new. Any other failure counts as new, because
// some never clear by retrying, such as a mailbox with no Sent folder yet: the
// recipient is flagged and the human approver decides. So does a search that gave up
// among look-alikes (no messages, but a NextCursor).
func (s *Service) trustOf(ctx context.Context, a store.Account, p provider.Provider, addr string, lookups *int) (string, error) {
	c, err := s.Store.GetContact(ctx, a.ID, addr)
	if err == nil {
		return c.Trust, nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return "", err
	}
	if p != nil && *lookups < maxSenderLookups {
		*lookups++
		res, err := p.Search(ctx, provider.Query{To: addr, ToExact: true, Mailbox: provider.MailboxSent, Limit: 1})
		if err != nil && transient(err) {
			return "", fmt.Errorf("%w: %w", errSentLookup, err)
		}
		if err == nil && len(res.Messages) > 0 {
			return store.TrustKnown, nil
		}
	}
	return store.TrustNew, nil
}

// transient reports whether a provider error may clear on a retry: a rate
// limit, a server error, a deadline or a network timeout.
func transient(err error) bool {
	var ne net.Error
	return errors.Is(err, provider.ErrRateLimited) || errors.Is(err, provider.ErrUnavailable) ||
		errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout())
}

// preview builds the approver preview. Every message field is parsed from the
// stored bytes; the banner fields come from the account.
func (s *Service) preview(ctx context.Context, a store.Account, m mailmsg.Parsed, action string, semantic bool) (api.Preview, error) {
	pv, err := s.accountPreview(ctx, a, action)
	if err != nil {
		return pv, err
	}
	pv.SemanticMatch = semantic
	pv.Message = &api.Message{
		From: strings.ToLower(m.From.Address), Subject: m.Subject, Body: m.Body,
		To: addrList(m.To), Cc: addrList(m.Cc), Bcc: addrList(m.Bcc),
	}
	if m.HTML != "" {
		pv.Message.HTML = true
		pv.Message.Extracted = mailmsg.ExtractedText(m.HTML)
		pv.Message.TextMismatch = mailmsg.TextMismatch(m.Body, m.HTML)
		pv.Message.LinkWarnings = mailmsg.LinkWarnings(m.HTML)
	}
	return pv, nil
}

// accountPreview fills the banner fields: the account, its colour, the other
// accounts for the look-alike warning and the last send.
func (s *Service) accountPreview(ctx context.Context, a store.Account, action string) (api.Preview, error) {
	nick := a.Nickname
	if strings.TrimSpace(nick) == "" {
		nick = a.Address
	}
	enabled := a.SendEnabled
	pv := api.Preview{
		Action: action, AccountID: a.ID, Nickname: nick, FromAddress: a.Address, DisplayName: a.DisplayName, Provider: a.Provider, Services: a.ServiceNames(),
		ColorIndex: a.ColorIndex, Color: a.Color, Pattern: a.Pattern, Logo: a.LogoID, LogoSHA256: store.LogoSHA256(ctx, s.Store, a), AccountStatus: a.Status, SendEnabled: &enabled,
	}
	accts, err := s.Store.ListAccounts(ctx, a.Owner)
	if err != nil {
		return pv, errf(CodeInternal, "could not list accounts")
	}
	for _, o := range accts {
		if o.ID == a.ID {
			continue
		}
		on := o.Nickname
		if strings.TrimSpace(on) == "" {
			on = o.Address
		}
		pv.Siblings = append(pv.Siblings, api.Sibling{AccountID: o.ID, Nickname: on, Address: o.Address, DisplayName: o.DisplayName, Provider: o.Provider, Services: o.ServiceNames(),
			HasLogo: o.LogoID != "", LogoSHA256: store.SiblingLogoSHA256(ctx, s.Store, a, o)})
	}
	if n, err := s.Store.HourlyCount(ctx, a.ID, s.now()); err == nil {
		pv.HourlyCap, pv.SentThisHour = a.HourlyCap, n
	}
	if evs, err := s.Store.ListAudit(ctx, a.Owner, s.now().Add(-30*24*time.Hour), 200); err == nil {
		for _, ev := range evs {
			if ev.AccountID == a.ID && ev.Tool == toolSendStatus && ev.Detail == store.SendSent {
				pv.LastSent = &api.LastSent{At: ev.At, Recipients: len(ev.Recipients)}
				break
			}
		}
	}
	return pv, nil
}

func addrList(l []mail.Address) []string {
	var out []string
	for _, a := range l {
		out = append(out, strings.ToLower(a.Address))
	}
	return out
}

// requestBatch groups per-message requests from one account into one
// email-send-batch approval: one banner, one tap, one passkey (R8).
func (s *Service) requestBatch(ctx context.Context, a store.Account, items []Item) (RequestOut, error) {
	var live []Item
	for _, it := range items {
		if it.Status == "pending" {
			live = append(live, it)
		}
	}
	if len(live) == 0 {
		return RequestOut{}, errf(CodeInvalid, "none of those drafts is waiting for approval; check their requests with email_send_status")
	}
	bp := api.BatchPayload{Owner: a.Owner, AccountID: a.ID, FromAddress: a.Address, Items: make([]api.BatchItem, 0, len(live))}
	ids := make([]string, 0, len(live))
	for _, it := range live {
		ap, err := s.Store.GetApproval(ctx, it.RequestID)
		if err != nil {
			return RequestOut{}, errf(CodeInternal, "could not read request %s", it.RequestID)
		}
		bp.Items = append(bp.Items, api.BatchItem{RequestID: it.RequestID, PayloadSHA256: ap.PayloadSHA256})
		ids = append(ids, it.RequestID)
	}
	sort.Strings(ids)
	canon, err := canonicalOf(bp)
	if err != nil {
		return RequestOut{}, errf(CodeInternal, "could not encode the batch")
	}
	pv, err := s.accountPreview(ctx, a, "Send these messages")
	if err != nil {
		return RequestOut{}, err
	}
	rawPreview, _ := json.Marshal(pv)
	h := sha256.Sum256([]byte("batch\x00" + a.ID + "\x00" + strings.Join(ids, "\x00")))
	key := hex.EncodeToString(h[:])
	resp, created, err := s.Approver.Create(ctx, api.CreateBody{IdempotencyKey: key, Kind: api.KindEmailSendBatch, Payload: canon, Preview: rawPreview})
	if err != nil {
		var ae *api.Error
		if errors.As(err, &ae) && ae.Code == "cross_account_batch" {
			return RequestOut{}, errf("cross_account_batch", "a batch holds sends from one account only")
		}
		return RequestOut{}, errf(CodeApprover, "the approval service could not create the batch: %s", describe(err))
	}
	if resp.PayloadSHA256 != api.SHA256(canon) {
		return RequestOut{}, errf(CodeInternal, "the approver hashed a different payload than moose sent")
	}
	_, _, err = s.Store.CreateApproval(ctx, store.Approval{
		ID: resp.RequestID, Owner: a.Owner, Kind: store.KindEmailSendBatch, AccountID: a.ID, IdempotencyKey: key,
		PayloadSHA256: api.SHA256(canon), Payload: canon, ApprovalURL: resp.ApprovalURL, Status: store.ApprovalPending,
		Created: s.now(), Expires: resp.ExpiresAt,
	}, s.now())
	if err != nil && !errors.Is(err, store.ErrConflict) {
		return RequestOut{}, errf(CodeInternal, "could not record the batch")
	}
	if created {
		s.audit(ctx, a, "email_request_send", resp.RequestID, nil, "", fmt.Sprintf("batch of %d", len(live)))
	}
	out := RequestOut{Status: "pending", RequestID: resp.RequestID, ApprovalURL: resp.ApprovalURL, Batch: true, Items: items}
	return out, nil
}

func (s *Service) audit(ctx context.Context, a store.Account, tool, requestID string, recips []string, bodySHA, detail string) {
	if err := s.Store.AppendAudit(ctx, auditEvent(a, tool, requestID, recips, bodySHA, detail, s.now())); err != nil {
		s.logf("audit", "err", err.Error())
	}
}

// auditEvent builds the audit entry of one request's step.
func auditEvent(a store.Account, tool, requestID string, recips []string, bodySHA, detail string, at time.Time) store.AuditEvent {
	return store.AuditEvent{
		At: at, Owner: a.Owner, RequestID: requestID, AccountID: a.ID, Tool: tool,
		Recipients: recips, BodySHA256: bodySHA, ApprovalID: requestID, Detail: detail,
	}
}
