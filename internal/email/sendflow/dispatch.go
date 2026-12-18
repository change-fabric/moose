package sendflow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/change-fabric/moose/internal/accounts/envelope"
	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/approver/api"
	"github.com/change-fabric/moose/internal/approver/receipt"
	"github.com/change-fabric/moose/internal/email/mailmsg"
	"github.com/change-fabric/moose/internal/email/provider"
)

// Status values StatusOut.Status takes, beyond the ledger states (claimed is
// internal; sent, failed, unknown and would_send come straight from the ledger).
const (
	StatusPending        = "pending"
	StatusDispatching    = "dispatching"
	StatusBlocked        = "blocked"
	StatusRateLimited    = "rate_limited"
	StatusAlreadyClaimed = "already_claimed"
	StatusDenied         = "denied"
	StatusExpired        = "expired"
	StatusReceiptInvalid = "receipt_invalid"
	StatusClaimed        = "claimed"
	StatusQueued         = "queued"
)

// ItemStatus is the state of one send request.
type ItemStatus struct {
	RequestID string `json:"request_id"`
	Status    string `json:"status"`
	// State is the send ledger state when a row exists.
	State       string `json:"state,omitempty"`
	AccountID   string `json:"account_id,omitempty"`
	FromAddress string `json:"from_address,omitempty"`
	ApprovalURL string `json:"approval_url,omitempty"`
	Note        string `json:"note,omitempty"`
	// ProviderMessageID is the id the provider gave the sent message.
	ProviderMessageID string `json:"provider_message_id,omitempty"`
	// After a send, the source draft is deleted when it still matches the
	// approved snapshot. SourceDraftRetained is true when it was kept (edited
	// since the approval, or the delete failed); SourceDraftID names it.
	SourceDraftRetained bool   `json:"source_draft_retained,omitempty"`
	SourceDraftID       string `json:"source_draft_id,omitempty"`
	// DryRun is true for would_send: email.send.live is off, so nothing left moose.
	DryRun bool `json:"dry_run,omitempty"`
	// Delivery is "bounced" when a delivery-failure notice for this message was
	// found (BounceStatus and BounceDiagnostic say what it reported). Empty means
	// none was found, which is not proof of delivery.
	Delivery         string `json:"delivery,omitempty"`
	BounceStatus     string `json:"bounce_status,omitempty"`
	BounceDiagnostic string `json:"bounce_diagnostic,omitempty"`
	// SentID is the id of the correlated Sent Items copy on a native draft-send.
	SentID string `json:"sent_id,omitempty"`
	// ReconcileAttempts counts looks for the Sent copy of a submitted or
	// unknown native send.
	ReconcileAttempts int `json:"reconcile_attempts,omitempty"`
	// NeedsOperator is true for an unknown send still unresolved 24 hours after
	// it was issued: the owner must check the Sent folder and mark it.
	NeedsOperator bool `json:"needs_operator,omitempty"`
}

// StatusOut is the answer to Status. For a batch, Items holds one entry per
// message, each dispatched individually.
type StatusOut struct {
	ItemStatus
	Items []ItemStatus `json:"items,omitempty"`
}

func (s *Service) out(ap store.Approval, status, note string) StatusOut {
	return StatusOut{ItemStatus: ItemStatus{RequestID: ap.ID, Status: status, Note: note, AccountID: ap.AccountID}}
}

func terminal(state string) bool {
	switch state {
	case store.SendSent, store.SendFailed, store.SendUnknown, store.SendWouldSend, store.SendSentMismatch:
		return true
	}
	return false
}

// Status reports a send request and, when its approval has arrived, dispatches
// it. It is safe to call any number of times, concurrently: the ledger decides
// who sends, and a message goes out at most once.
func (s *Service) Status(ctx context.Context, owner, requestID string) (StatusOut, error) {
	ap, err := s.Store.GetApproval(ctx, requestID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && ap.Owner != owner) {
		return StatusOut{}, errf(CodeNotFound, "no send request %q", requestID)
	}
	if err != nil {
		return StatusOut{}, errf(CodeInternal, "could not read the request")
	}
	switch ap.Kind {
	case store.KindEmailSend:
		return s.statusItem(ctx, ap)
	case store.KindEmailSendBatch:
		return s.statusBatch(ctx, ap)
	}
	return StatusOut{}, errf(CodeNotFound, "%q is not a send request", requestID)
}

func (s *Service) account(ctx context.Context, ap store.Approval) (store.Account, error) {
	a, err := s.Store.GetAccount(ctx, ap.Owner, ap.AccountID)
	if err != nil {
		return store.Account{}, errf(CodeInternal, "could not read the account for this request")
	}
	return a, nil
}

// sentNote is the note for the sent state. The provider accepting a message
// is all moose can see at send time; a bounce can still arrive later (#138).
const sentNote = "The provider accepted the message. Delivery is not confirmed: a bounce can still arrive later."

// fromRow renders a ledger row.
func (s *Service) fromRow(ap store.Approval, a store.Account, row store.SendRow) StatusOut {
	o := StatusOut{ItemStatus: ItemStatus{RequestID: ap.ID, Status: row.State, State: row.State, AccountID: ap.AccountID, FromAddress: a.Address,
		ProviderMessageID: row.ProviderMessageID, SentID: row.SentID, ReconcileAttempts: row.ReconcileAttempts}}
	switch row.State {
	case store.SendSent:
		o.Note = sentNote
	case store.SendWouldSend:
		o.DryRun = true
		o.Note = "Approved and ready, but live sending is switched off (email.send.live is false), so nothing was sent."
	case store.SendFailed:
		o.Note = "The send was refused before anything was delivered. The hourly cap slot was released."
	case store.SendUnknown:
		o.Note = "It is not known whether the message left. Check the Sent folder before sending again; moose will not retry it."
		if row.StagingID != "" {
			o.Note = "It is not known whether the message left. moose will not retry it; it keeps looking for the sent copy by its staging id."
			if s.needsOperator(row) {
				o.NeedsOperator = true
				o.Note = "It is still not known whether the message left, 24 hours after it was issued. Check the Sent folder, then mark it sent or not sent. moose will not retry it."
			}
		}
	case store.SendSubmitted:
		o.Note = "The provider accepted the message for sending. Sending is asynchronous, so it is not yet confirmed; call again and moose will look for the sent copy."
	case store.SendSentMismatch:
		o.Note = "The sent copy does not match the approved message. Mail may have been delivered. It will not be retried; the owner has been alerted and sending for this provider is switched off pending investigation."
	case store.SendDispatching, store.SendStaging:
		o.Note = "The send is in progress."
	}
	return o
}

// statusItem answers one send's status and then pushes whatever outcomes its
// ledger transitions queued (A8). The push is best effort and runs after the
// answer is known, so a slow or failing approver never changes it; the sweeper
// retries what did not land.
func (s *Service) statusItem(ctx context.Context, ap store.Approval) (StatusOut, error) {
	out, err := s.statusLedger(ctx, ap)
	s.pushOutcomes(ctx, ap.ID)
	return out, err
}

// fromLedger answers from an existing send-ledger row.
func (s *Service) fromLedger(ctx context.Context, ap store.Approval, a store.Account, row store.SendRow) (StatusOut, error) {
	switch {
	case reconcilable(row):
		return s.reconcile(ctx, ap, a, row)
	case terminal(row.State):
		if s.postSendDue(row) {
			if _, err := s.settlePostSend(ctx, row, ap, nil, a, nil); err != nil {
				// The answer stands; the pending mark keeps the work for a later
				// read or the sweeper.
				s.logf("recover post-send", "request", ap.ID, "err", err.Error())
			}
		}
		return s.withBounce(ctx, a, row, s.fromRow(ap, a, row)), nil
	case row.State == store.SendStaging:
		return s.stagingRow(ctx, ap, a, row)
	case row.State == store.SendDispatching:
		return s.dispatching(ctx, ap, a, row)
	case row.State == store.SendClaimed:
		return s.resume(ctx, ap, a, row)
	}
	return StatusOut{}, errf(CodeInternal, "the send ledger holds an unknown state %q", row.State)
}

func (s *Service) statusLedger(ctx context.Context, ap store.Approval) (StatusOut, error) {
	a, err := s.account(ctx, ap)
	if err != nil {
		return StatusOut{}, err
	}
	// 1. The local ledger first: a terminal row is the answer, and the
	// approver is not asked.
	row, err := s.Store.GetSend(ctx, ap.ID)
	switch {
	case err == nil:
		return s.fromLedger(ctx, ap, a, row)
	case !errors.Is(err, store.ErrNotFound):
		return StatusOut{}, errf(CodeInternal, "could not read the send ledger")
	}

	// 2. Nothing claimed yet. Ask the approver.
	switch ap.Status {
	case store.ApprovalDenied:
		return s.out(ap, StatusDenied, "The approval was denied. Nothing was sent."), nil
	case store.ApprovalExpired:
		return s.out(ap, StatusExpired, "The approval expired before it was decided. Request the send again."), nil
	}
	// An enable the owner approved since the last call is applied first, so a
	// send that waited on it can go ahead. A failure leaves the account as it
	// was; the send then stays pending below.
	if !a.SendEnabled && a.Status == store.StatusOK {
		fresh, _, err := s.ApplyEnable(ctx, a)
		if err != nil {
			// The enable's failure is its own request's to report, never this send's.
			s.logf("apply enable", "request", ap.ID, "err", err.Error())
		}
		a = fresh
	}
	st, err := s.Approver.Status(ctx, ap.ID)
	if err != nil {
		s.logf("approver status", "err", err.Error())
		o := s.out(ap, StatusPending, "The approval service could not be reached; nothing was claimed. Try again shortly.")
		o.ApprovalURL = ap.ApprovalURL
		return o, nil
	}
	switch st.Status {
	case "pending":
		o := s.out(ap, StatusPending, "Waiting for the passkey approval.")
		o.ApprovalURL = ap.ApprovalURL
		return o, nil
	case "denied", "expired":
		s.closeRequest(ctx, ap, st.Status)
		if st.Status == "denied" {
			return s.out(ap, StatusDenied, "The approval was denied. Nothing was sent."), nil
		}
		return s.out(ap, StatusExpired, "The approval expired before it was decided. Request the send again."), nil
	case "approved":
	default: // consumed, or anything unknown
		// A concurrent call may have claimed and consumed it after step 1
		// read the ledger; its row is then the answer.
		if row, err := s.Store.GetSend(ctx, ap.ID); err == nil {
			return s.fromLedger(ctx, ap, a, row)
		}
		return s.out(ap, StatusAlreadyClaimed, "This approval was already used."), nil
	}

	// 3. Verify the receipt against what moose stored when it made the request.
	if err := s.verify(ctx, ap, st); err != nil {
		s.logf("receipt rejected", "request", ap.ID, "err", err.Error())
		s.reportEarly(ctx, ap.ID, "receipt_invalid")
		return s.out(ap, StatusReceiptInvalid, "The approval's receipt did not verify against the stored request, so nothing was sent."), nil
	}

	// 4. Recheck the kill switch, send_enabled and the account status. Send
	// being off on a healthy account is not a failure: the send waits, still
	// pending, for the enable approval. The approval page shows it as
	// waiting_for_enable, and the enable's own execution (or the sweeper) runs
	// this send once the enable is applied.
	if !a.SendEnabled && a.Status == store.StatusOK {
		s.reportEarly(ctx, ap.ID, ReasonWaitingForEnable)
		o := s.out(ap, StatusPending, "The send is approved, but sending is not enabled for "+a.Address+" yet. It stays pending, nothing was claimed. Once the owner approves the enable (email_account_enable_send gives the link), call this again.")
		o.FromAddress = a.Address
		return o, nil
	}
	if e := s.blocked(ctx, a); e != nil {
		s.reportEarly(ctx, ap.ID, "blocked")
		o := s.out(ap, StatusBlocked, e.Msg)
		o.FromAddress = a.Address
		return o, nil
	}

	// 5. Claim the ledger row and an hourly cap slot in one transaction.
	claim := store.SendRow{RequestID: ap.ID, Owner: ap.Owner, AccountID: ap.AccountID, Created: s.now(),
		LeaseOwner: s.worker(), LeaseExpires: s.now().Add(s.leaseTTL())}
	switch err := s.Store.ClaimSend(ctx, claim, a.HourlyCap); {
	case errors.Is(err, store.ErrAlreadyClaimed):
		cur, gerr := s.Store.GetSend(ctx, ap.ID)
		if gerr == nil && terminal(cur.State) {
			return s.fromRow(ap, a, cur), nil
		}
		o := s.out(ap, StatusAlreadyClaimed, "Another call is already sending this request.")
		if gerr == nil {
			o.State = cur.State
		}
		return o, nil
	case errors.Is(err, store.ErrRateLimited):
		s.reportEarly(ctx, ap.ID, "rate_limited")
		return s.out(ap, StatusRateLimited, "The account's hourly send cap is reached; nothing was claimed. Call again once the hour has turned. An approval stays valid for 15 minutes, so if the cap does not clear in time, request the send again."), nil
	case err != nil:
		return StatusOut{}, errf(CodeInternal, "could not claim the send")
	}
	claim.State = store.SendClaimed
	return s.afterClaim(ctx, ap, a, claim)
}

// resume continues a row found in claimed: the claim and cap slot are held, so
// it picks up at the consume step. The kill switch and the account are checked
// again first; if they block, the row stays claimed and a later call resumes.
func (s *Service) resume(ctx context.Context, ap store.Approval, a store.Account, row store.SendRow) (StatusOut, error) {
	// The lease decides who continues. A live lease held by another worker is
	// never stolen; one that expired belonged to a worker that died before the
	// provider call (dispatching is written first), so it is retried here.
	leased, err := s.Store.LeaseSend(ctx, ap.ID, s.worker(), s.leaseTTL(), s.now())
	switch {
	case errors.Is(err, store.ErrLeaseHeld):
		o := s.out(ap, StatusAlreadyClaimed, "Another worker is already sending this request.")
		o.State = store.SendClaimed
		return o, nil
	case err != nil:
		return s.lost(ctx, ap, a, err)
	}
	row = leased
	// A claim is never carried past the approval's window: a send held that
	// long (by the kill switch, a reconnect, an approver outage) is ended,
	// not delivered late when the block lifts.
	if !s.now().Before(row.Created.Add(ResumeWindow)) {
		return s.failClaimed(ctx, ap, a, "The send was held past its approval window and was not sent. Request it again if it is still wanted.")
	}
	if e := s.blocked(ctx, a); e != nil {
		return s.heldClaim(ctx, ap, a, e)
	}
	return s.afterClaim(ctx, ap, a, row)
}

// ResumeWindow bounds how long a claimed send may wait for a block to lift
// before it is ended unsent. It matches the approver's receipt lifetime, so a
// held send never goes out later than an unclaimed approval could.
const ResumeWindow = 15 * time.Minute

// heldClaim answers a claimed send that a block stopped. Sending switched off
// for the account is the owner saying stop, so the send ends at once and
// nothing goes out when sending is enabled again. Anything else (the kill
// switch, a reconnect, a read failure) keeps the claim for a later call,
// within ResumeWindow.
func (s *Service) heldClaim(ctx context.Context, ap store.Approval, a store.Account, e *Error) (StatusOut, error) {
	if e.Code == CodeSendDisabled {
		return s.failClaimed(ctx, ap, a, "Sending was switched off for "+a.Address+" after the approval, so this send was not sent.")
	}
	o := s.out(ap, StatusBlocked, e.Msg)
	o.State, o.FromAddress = store.SendClaimed, a.Address
	return o, nil
}

// afterClaim runs steps 6 to 9: consume, then would_send or messages.send.
func (s *Service) afterClaim(ctx context.Context, ap store.Approval, a store.Account, row store.SendRow) (StatusOut, error) {
	// 6. Consume as this request's own claimant. Idempotent.
	if _, err := s.Approver.Consume(ctx, ap.ID, ap.ID); err != nil {
		var ae *api.Error
		switch {
		case errors.Is(err, api.ErrAlreadyConsumed):
			return s.failClaimed(ctx, ap, a, "The approval was already consumed by another claimant.")
		case errors.As(err, &ae) && (ae.Status == http.StatusGone || ae.Status == http.StatusConflict):
			return s.failClaimed(ctx, ap, a, "The approval could no longer be consumed ("+ae.Code+").")
		}
		s.logf("consume", "request", ap.ID, "err", err.Error())
		o := s.out(ap, StatusClaimed, "The send is claimed but the approval service could not be reached to consume it. Call again to continue; it will not be sent twice.")
		o.State, o.FromAddress = store.SendClaimed, a.Address
		return o, nil
	}
	if _, err := s.Store.TransitionApproval(ctx, ap.ID, []string{store.ApprovalPending}, store.ApprovalConsumed, false); err != nil && !errors.Is(err, store.ErrInvalidTransition) {
		s.logf("mark consumed", "request", ap.ID, "err", err.Error())
	}

	snapshot, perr := s.openSnapshot(ctx, ap, a)
	if perr != "" {
		return s.failClaimed(ctx, ap, a, perr)
	}

	// 7. Without live sending, stop at would_send.
	if !s.Live {
		next, err := s.Store.AdvanceSend(ctx, ap.ID, store.SendClaimed, store.SendWouldSend, "", s.now())
		if err != nil {
			return s.lost(ctx, ap, a, err)
		}
		s.finish(ctx, ap, a, next)
		return s.fromRow(ap, a, next), nil
	}
	// The switch, the account's send flag and its status can all change while
	// we consumed, so read the account again right before the provider call.
	fresh, err := s.account(ctx, ap)
	if err != nil {
		o := s.out(ap, StatusClaimed, "The send is claimed but the account could not be read. Call again to continue; it will not be sent twice.")
		o.State, o.FromAddress = store.SendClaimed, a.Address
		return o, nil
	}
	a = fresh
	if e := s.blocked(ctx, a); e != nil {
		return s.heldClaim(ctx, ap, a, e)
	}
	p, err := s.Providers.Provider(ctx, a)
	if err != nil {
		// Nothing was sent: the provider could not even be opened.
		return s.failClaimed(ctx, ap, a, "The mailbox could not be opened.")
	}
	if ns, ok := p.(provider.NativeSender); ok && p.Capabilities().NativeDraftSend {
		return s.dispatchNative(ctx, ap, a, row, p, ns, snapshot)
	}
	if _, err := s.Store.AdvanceSend(ctx, ap.ID, store.SendClaimed, store.SendDispatching, "", s.now()); err != nil {
		return s.lost(ctx, ap, a, err)
	}
	sctx, cancel := context.WithTimeout(ctx, s.dispatchTimeout())
	sent, err := sendSnapshot(sctx, p, snapshot, ap.ThreadID)
	cancel()
	if err != nil {
		if definite(err) {
			return s.failDispatching(ctx, ap, a, "The provider refused the message: "+refusalReason(err))
		}
		next, aerr := s.Store.AdvanceSend(ctx, ap.ID, store.SendDispatching, store.SendUnknown, "", s.now())
		if aerr != nil {
			return s.lost(ctx, ap, a, aerr)
		}
		s.audit(ctx, a, toolSendStatus, ap.ID, nil, ap.RFC822SHA256, store.SendUnknown)
		return s.fromRow(ap, a, next), nil
	}
	// 8. Persist the provider message id with the move to sent, before any cleanup.
	var next store.SendRow
	for range 3 {
		if next, err = s.Store.AdvanceSend(ctx, ap.ID, store.SendDispatching, store.SendSent, sent.MessageID, s.now()); err == nil {
			break
		}
		if errors.Is(err, store.ErrConflict) {
			break
		}
	}
	if err != nil {
		// The provider accepted it but the ledger could not say so. The row
		// stays dispatching and resolves to unknown, never to a second send.
		s.logf("record sent", "request", ap.ID, "err", err.Error())
		o := s.out(ap, StatusDispatching, "The message was handed to the provider but could not be recorded. It will be reported as unknown; check the Sent folder.")
		o.State = store.SendDispatching
		return o, nil
	}
	// 9. After sent: enroll the approved trust changes and drop the snapshot,
	// then discard the source draft if it is still what was approved.
	s.finish(ctx, ap, a, next)
	o := s.fromRow(ap, a, next)
	if !s.discardDraft(ctx, p, ap) {
		o.SourceDraftRetained, o.SourceDraftID = true, ap.DraftID
		o.Note = sentNote + " The source draft was kept because it changed after approval or could not be deleted; discard it if you do not need it."
	}
	return o, nil
}

// sendSnapshot hands the approved bytes to the provider. A NoDraft provider
// (Proton) gets them through SubmitRaw, which touches no draft and files no
// Sent copy; every other provider through SendDraft, as before.
func sendSnapshot(ctx context.Context, p provider.Provider, snapshot []byte, threadID string) (provider.SentMessage, error) {
	if rs, ok := p.(provider.RawSubmitter); ok && p.Capabilities().NoDraft {
		return rs.SubmitRaw(ctx, snapshot)
	}
	return p.SendDraft(ctx, snapshot, threadID)
}

// discardDraft deletes the source draft after a send, but only when its bytes
// still hash to the approved snapshot, so later edits are never lost. It
// reports whether the draft is gone. On Graph GetDraftRaw is the canonical
// rebuild (mailmsg.Build over the draft's JSON, Date pinned to
// lastModifiedDateTime), so the comparison is of that rebuild with the
// approved snapshot, never of raw MIME, which Exchange decorates.
func (s *Service) discardDraft(ctx context.Context, p provider.Provider, ap store.Approval) bool {
	if ap.DraftID == "" {
		return true // a draft-less request (Capabilities.NoDraft) has no draft to touch
	}
	raw, err := p.GetDraftRaw(ctx, ap.DraftID)
	if errors.Is(err, provider.ErrNotFound) {
		return true
	}
	if err != nil {
		s.logf("read sent draft", "request", ap.ID, "err", err.Error())
		return false
	}
	if sum := sha256.Sum256(raw); hex.EncodeToString(sum[:]) != ap.RFC822SHA256 {
		return false
	}
	if err := p.DeleteDraft(ctx, ap.DraftID); err != nil && !errors.Is(err, provider.ErrNotFound) {
		s.logf("delete sent draft", "request", ap.ID, "err", err.Error())
		return false
	}
	return true
}

// dispatching handles a row found in dispatching. A call in flight keeps it
// fresh; one that is stale belonged to a crashed call and becomes unknown.
func (s *Service) dispatching(ctx context.Context, ap store.Approval, a store.Account, row store.SendRow) (StatusOut, error) {
	if s.now().Sub(row.Updated) < s.staleAfter() {
		o := s.fromRow(ap, a, row)
		o.Status = StatusDispatching
		return o, nil
	}
	next, err := s.Store.AdvanceSend(ctx, ap.ID, store.SendDispatching, store.SendUnknown, "", s.now())
	if err != nil {
		return s.lost(ctx, ap, a, err)
	}
	s.audit(ctx, a, toolSendStatus, ap.ID, nil, ap.RFC822SHA256, store.SendUnknown)
	return s.fromRow(ap, a, next), nil
}

// lost handles a conditional write that found the ledger already moved: another
// call won, so report what it left.
func (s *Service) lost(ctx context.Context, ap store.Approval, a store.Account, err error) (StatusOut, error) {
	if !errors.Is(err, store.ErrConflict) {
		return StatusOut{}, errf(CodeInternal, "could not update the send ledger")
	}
	cur, gerr := s.Store.GetSend(ctx, ap.ID)
	if gerr != nil {
		return StatusOut{}, errf(CodeInternal, "could not read the send ledger")
	}
	if terminal(cur.State) {
		return s.fromRow(ap, a, cur), nil
	}
	o := s.out(ap, StatusAlreadyClaimed, "Another call is already sending this request.")
	o.State = cur.State
	return o, nil
}

// openSnapshot opens the sealed bytes and checks them against the hashes in
// the stored request, so only the approved bytes can go out. The returned
// string is a failure reason, empty on success.
func (s *Service) openSnapshot(ctx context.Context, ap store.Approval, a store.Account) ([]byte, string) {
	if len(ap.Snapshot) == 0 {
		return nil, "The stored message snapshot is gone."
	}
	raw, err := s.Seal.Open(ctx, ap.Snapshot, envelope.Context{Owner: a.Owner, AccountID: a.ID})
	if err != nil {
		return nil, "The stored message snapshot could not be opened."
	}
	sum := sha256.Sum256(raw)
	if hex.EncodeToString(sum[:]) != ap.RFC822SHA256 {
		return nil, "The stored message snapshot does not match its approved hash."
	}
	var pl api.EmailSendPayload
	if err := json.Unmarshal(ap.Payload, &pl); err != nil || pl.RFC822SHA256 != ap.RFC822SHA256 || pl.AccountID != a.ID {
		return nil, "The stored request does not match its snapshot."
	}
	m, err := mailmsg.ParseSendable(raw)
	if err != nil || !strings.EqualFold(m.From.Address, a.Address) {
		return nil, "The stored message is not sendable from this account."
	}
	return raw, ""
}

// definite reports a provider error that means the message was not accepted.
func definite(err error) bool {
	for _, target := range []error{provider.ErrAuth, provider.ErrNotFound, provider.ErrInvalidQuery, provider.ErrRejected, provider.ErrRateLimited} {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}

func refusalReason(err error) string {
	switch {
	case errors.Is(err, provider.ErrAuth):
		return "the account needs to be reconnected"
	case errors.Is(err, provider.ErrRateLimited):
		return "the provider is rate limiting this account"
	}
	return "it was rejected"
}

// failClaimed moves a claimed row to failed (releasing the cap slot) and ends
// the request.
func (s *Service) failClaimed(ctx context.Context, ap store.Approval, a store.Account, why string) (StatusOut, error) {
	return s.failFrom(ctx, ap, a, store.SendClaimed, why)
}

func (s *Service) failDispatching(ctx context.Context, ap store.Approval, a store.Account, why string) (StatusOut, error) {
	return s.failFrom(ctx, ap, a, store.SendDispatching, why)
}

func (s *Service) failFrom(ctx context.Context, ap store.Approval, a store.Account, from, why string) (StatusOut, error) {
	if err := s.Store.FailSend(ctx, ap.ID, from, s.now()); err != nil {
		return s.lost(ctx, ap, a, err)
	}
	cur, err := s.Store.GetSend(ctx, ap.ID)
	if err != nil {
		return StatusOut{}, errf(CodeInternal, "could not read the send ledger")
	}
	s.finish(ctx, ap, a, cur)
	o := s.fromRow(ap, a, cur)
	o.Note = why + " " + o.Note
	return o, nil
}

// finish runs the cleanup that follows a terminal outcome: deletion of the
// message snapshot, then, only after a real send, the post-send work
// (enrollment of the approved trust changes and the sent audit entry);
// otherwise the outcome's audit entry. Only unknown keeps the snapshot, until
// its 24 hour backstop. After a send the snapshot is dropped first, whatever
// the rest of the post-send work does: that work reads only the payload, so
// no content is kept to drive a retry.
func (s *Service) finish(ctx context.Context, ap store.Approval, a store.Account, row store.SendRow) {
	var pl api.EmailSendPayload
	_ = json.Unmarshal(ap.Payload, &pl)
	if row.State == store.SendSent {
		if err := s.postSend(ctx, ap, a, pl, row); err != nil {
			// The ledger still marks the work pending; recoverSent retries it.
			s.logf("post-send", "request", ap.ID, "err", err.Error())
		}
		return
	}
	s.audit(ctx, a, toolSendStatus, ap.ID, pl.Recipients, ap.RFC822SHA256, row.State)
	if err := s.dropSnapshot(ctx, ap.ID); err != nil {
		s.logf("delete snapshot", "request", ap.ID, "err", err.Error())
	}
}

// dropSnapshot deletes the sealed snapshot. An approval already consumed
// without one, or gone, counts as dropped.
func (s *Service) dropSnapshot(ctx context.Context, requestID string) error {
	_, err := s.Store.TransitionApproval(ctx, requestID, []string{store.ApprovalPending, store.ApprovalConsumed}, store.ApprovalConsumed, true)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	return err
}

// postSend does the work a sent row owes, every step idempotent, and clears
// the ledger's pending mark only once all of it succeeded: the snapshot
// delete (first, so content goes whatever else fails), the contact batch
// (claimed once per request), the results (taken once by the ledger) and the
// sent audit entry (written once per request, at the sent time). A failed
// delete does not stop the rest, but keeps the row pending so it is retried.
func (s *Service) postSend(ctx context.Context, ap store.Approval, a store.Account, pl api.EmailSendPayload, row store.SendRow) error {
	dropErr := s.dropSnapshot(ctx, ap.ID)
	results, err := s.enroll(ctx, ap, a, pl)
	if err != nil {
		return err
	}
	if err := s.recordTrust(ctx, ap.ID, results); err != nil {
		return err
	}
	if err := s.auditSent(ctx, ap, a, pl, sentAt(row)); err != nil {
		return err
	}
	if dropErr != nil {
		return dropErr
	}
	return s.Store.MarkPostSendDone(ctx, ap.ID)
}

// sentAt is when the row moved to sent. Rows from before SentAt existed fall
// back to Updated.
func sentAt(row store.SendRow) time.Time {
	if !row.SentAt.IsZero() {
		return row.SentAt
	}
	return row.Updated
}

// enroll applies the trust changes the approval carried and records every other
// recipient as known (the account has now written to them), through
// version-checked contact batches keyed by the request: a block set before or
// during the write is kept, tags are kept, and each batch lands whole or not
// at all. It returns what happened to each trust change, so the approver can
// show the real result.
//
// Each batch is claimed once. A second caller (a stalled original call and a
// recovery, or two recoveries) gets ErrBatchApplied and reads the first
// caller's row, so both report the same results. A request made before the
// request-time cap may hold more trust changes than one batch; those are
// applied in several batches (enrollChunks), each all or none. Any error
// returns with no results, and the retry skips the batches already applied.
func (s *Service) enroll(ctx context.Context, ap store.Approval, a store.Account, pl api.EmailSendPayload) ([]store.TrustResult, error) {
	changed := map[string]bool{}
	var trust, known []string
	for _, c := range pl.TrustChanges {
		addr := strings.ToLower(c.Address)
		if !changed[addr] {
			changed[addr] = true
			trust = append(trust, addr)
		}
	}
	for _, r := range pl.Recipients {
		addr := strings.ToLower(r)
		if !changed[addr] && !strings.EqualFold(addr, a.Address) {
			changed[addr] = true
			known = append(known, addr)
		}
	}
	results, err := s.applyChunks(ctx, ap, a, enrollChunks(trust, known, false))
	if errors.Is(err, store.ErrBatchTooLarge) {
		// A request made before the cap can need more known marks than one
		// batch holds. The refused batch wrote nothing, its claim included, so
		// the split batches can reuse the request's claim ids.
		results, err = s.applyChunks(ctx, ap, a, enrollChunks(trust, known, true))
	}
	return results, err
}

// applyChunks applies each batch under its claim id: the request id, then
// request id #1, #2 and so on.
func (s *Service) applyChunks(ctx context.Context, ap store.Approval, a store.Account, chunks []enrollChunk) ([]store.TrustResult, error) {
	var results []store.TrustResult
	for i, c := range chunks {
		id := ap.ID
		if i > 0 {
			id = fmt.Sprintf("%s#%d", ap.ID, i)
		}
		row, err := s.Store.ApplyContactBatch(ctx, store.ContactBatchRow{RequestID: id, Owner: a.Owner, AccountID: a.ID, Known: c.known, Created: s.now()}, c.trust)
		if errors.Is(err, store.ErrBatchApplied) {
			row, err = s.Store.GetContactBatch(ctx, id)
		}
		if err != nil {
			return nil, err
		}
		results = append(results, trustResults(c.trust, row.Applied, row.Skipped)...)
	}
	return results, nil
}

// enrollChunk is one contact batch of an enrollment.
type enrollChunk struct{ trust, known []string }

// enrollChunks splits an enrollment into contact batches. A request within
// the cap is always one batch: the store writes a known mark only for a
// recipient with no contact, so its writes stay within enrollWrites, which
// fits one transaction. Only a request made before the cap, with more trust
// changes than one batch holds, is split: at most store.MaxContactBatch trust
// changes per batch, and known marks filling the last batch up to
// store.MaxTransactWrites (one write is the claim, and each mark is counted
// as a write) before starting another.
//
// split forces the second form, for a batch within the cap that the store
// still refused as too large (a request made before the cap whose recipients
// had no contacts).
func enrollChunks(trust, known []string, split bool) []enrollChunk {
	if len(trust)+len(known) == 0 {
		return nil
	}
	if len(trust) <= store.MaxContactBatch && !split {
		return []enrollChunk{{trust: trust, known: known}}
	}
	var cs []enrollChunk
	for i := 0; i < len(trust); i += store.MaxContactBatch {
		cs = append(cs, enrollChunk{trust: trust[i:min(i+store.MaxContactBatch, len(trust))]})
	}
	for _, k := range known {
		if len(cs) == 0 || 1+len(cs[len(cs)-1].trust)+len(cs[len(cs)-1].known) >= store.MaxTransactWrites {
			cs = append(cs, enrollChunk{})
		}
		last := &cs[len(cs)-1]
		last.known = append(last.known, k)
	}
	return cs
}

// enrollWrites bounds the writes of an enroll batch for a request within the
// cap: the claim, at most store.MaxContactBatch trust changes (policy refuses
// more), and a known mark only for a recipient with no contact row, which
// policy makes a trust change unless one of its maxSenderLookups Sent searches
// found it. Recipients that already have a contact cost no write. The bound is
// not 1 plus mailmsg.MaxRecipients (that is 101); it is this smaller sum.
const enrollWrites = 1 + store.MaxContactBatch + maxSenderLookups

// The conversion fails to compile if enrollWrites exceeds one transaction.
const _ = uint(store.MaxTransactWrites - enrollWrites)

// trustResults maps each trust change to trusted (applied) or kept_blocked
// (skipped). The batch reports every address as one or the other.
func trustResults(trust, applied, skipped []string) []store.TrustResult {
	var out []store.TrustResult
	for _, addr := range trust {
		r := store.TrustResultFailed // unreachable: a batch lists every address
		switch {
		case slices.Contains(applied, addr):
			r = store.TrustResultTrusted
		case slices.Contains(skipped, addr):
			r = store.TrustResultKeptBlocked
		}
		out = append(out, store.TrustResult{AddressSHA256: store.AddressSHA256(addr), Result: r})
	}
	return out
}

// recordTrust writes the enrollment results to the ledger, which queues them
// for the approver. The ledger takes them once, so ErrConflict means they are
// already there.
func (s *Service) recordTrust(ctx context.Context, requestID string, results []store.TrustResult) error {
	if len(results) == 0 {
		return nil
	}
	if _, err := s.Store.RecordSendTrust(ctx, requestID, results, s.now()); err != nil && !errors.Is(err, store.ErrConflict) {
		return err
	}
	return nil
}

// auditSent writes the sent audit entry once per request, keyed by the
// request and the sent state, at the sent time, so the call that sent and a
// recovery that overlaps or follows it leave one entry with the same time.
func (s *Service) auditSent(ctx context.Context, ap store.Approval, a store.Account, pl api.EmailSendPayload, at time.Time) error {
	err := s.Store.AppendAuditOnce(ctx, auditEvent(a, toolSendStatus, ap.ID, pl.Recipients, ap.RFC822SHA256, store.SendSent, at), ap.ID+"#"+store.SendSent)
	if errors.Is(err, store.ErrConflict) {
		return nil
	}
	return err
}

// TrustRecoveryGrace is how long after the move to sent a status read or the
// sweeper waits before redoing pending post-send work. The shared batch makes
// an overlap with a still running original call agree, so the grace only
// spares the normal path a redundant pass.
const TrustRecoveryGrace = 2 * time.Minute

// postSendDue reports whether a sent row's post-send work is still pending
// past the grace.
func (s *Service) postSendDue(row store.SendRow) bool {
	return row.State == store.SendSent && row.PostSendPending && s.now().Sub(sentAt(row)) >= TrustRecoveryGrace
}

// recoverSent redoes the post-send work of a sent row whose call died or lost
// a step after the move to sent, including before enroll ran, and drops the
// snapshot if that call died before it could. Recovery may promote a known
// contact to trusted: the approval authorized that change, owners cannot set
// a contact to known (only block or tag), and a block still wins.
func (s *Service) recoverSent(ctx context.Context, ap store.Approval, a store.Account, row store.SendRow) error {
	var pl api.EmailSendPayload
	if err := json.Unmarshal(ap.Payload, &pl); err != nil {
		return &permanentError{reason: "bad_payload", err: err}
	}
	return s.postSend(ctx, ap, a, pl, row)
}

// PostSendMaxAge is how long post-send work is retried after the send before
// it is abandoned, so a row whose failure never clears does not sit in the
// sweep index for the ledger's whole life.
const PostSendMaxAge = 7 * 24 * time.Hour

// permanentError is a post-send failure no retry can fix.
type permanentError struct {
	reason string
	err    error
}

func (e *permanentError) Error() string { return e.reason + ": " + e.err.Error() }
func (e *permanentError) Unwrap() error { return e.err }

// settlePostSend runs the due post-send work of a sent row and decides how it
// ends. Done, it returns (false, nil). A transient failure returns the error
// and leaves the work pending for the next read or sweep. A permanent one
// (the approval or account is gone, the payload does not decode) or any
// failure older than PostSendMaxAge abandons the work: one audit entry with
// a reason code and no content, and the row leaves the sweep index. It then
// returns (true, nil), so the sweep does not count it as an error.
func (s *Service) settlePostSend(ctx context.Context, row store.SendRow, ap store.Approval, aerr error, a store.Account, accErr error) (bool, error) {
	var reason string
	var err error
	switch {
	case errors.Is(aerr, store.ErrNotFound):
		reason = "approval_gone"
	case aerr != nil:
		err = aerr
	case errors.Is(accErr, store.ErrNotFound):
		reason = "account_gone"
	case accErr != nil:
		err = accErr
	default:
		err = s.recoverSent(ctx, ap, a, row)
		var pe *permanentError
		if errors.As(err, &pe) {
			reason = pe.reason
		}
	}
	if reason == "" && err != nil && s.now().Sub(sentAt(row)) >= PostSendMaxAge {
		reason = "expired"
	}
	if reason == "" {
		return false, err
	}
	s.logf("post-send abandoned", "request", row.RequestID, "reason", reason)
	return true, s.abandonPostSend(ctx, row, reason)
}

// abandonPostSend ends post-send work that cannot finish. The snapshot delete
// is still tried, since no content may outlive the send; the audit entry is
// written once; then the pending mark is cleared, which takes the row out of
// the sweep index. A failure here is transient and retried.
func (s *Service) abandonPostSend(ctx context.Context, row store.SendRow, reason string) error {
	if err := s.dropSnapshot(ctx, row.RequestID); err != nil && !errors.Is(err, store.ErrInvalidTransition) {
		return err
	}
	e := store.AuditEvent{At: s.now(), Owner: row.Owner, RequestID: row.RequestID, AccountID: row.AccountID,
		Tool: toolSendStatus, ApprovalID: row.RequestID, Detail: "post_send_abandoned:" + reason}
	if err := s.Store.AppendAuditOnce(ctx, e, row.RequestID+"#post_send_abandoned"); err != nil && !errors.Is(err, store.ErrConflict) {
		return err
	}
	return s.Store.MarkPostSendDone(ctx, row.RequestID)
}

// closeRequest records a denied or expired request locally and drops its
// snapshot.
func (s *Service) closeRequest(ctx context.Context, ap store.Approval, status string) {
	to := store.ApprovalDenied
	if status == "expired" {
		to = store.ApprovalExpired
	}
	if _, err := s.Store.TransitionApproval(ctx, ap.ID, []string{store.ApprovalPending}, to, true); err != nil && !errors.Is(err, store.ErrInvalidTransition) {
		s.logf("close request", "request", ap.ID, "err", err.Error())
	}
}

// verify checks an approved status against the request moose stored. A receipt
// for another request, another payload or another kind, an expired one, and
// one that a batch did not list this request in, all fail.
func (s *Service) verify(ctx context.Context, ap store.Approval, st api.StatusResponse) error {
	canon, err := api.Canonical(ap.Payload)
	if err != nil || api.SHA256(canon) != ap.PayloadSHA256 {
		return errors.New("the stored payload does not match its stored hash")
	}
	if st.RequestID != ap.ID {
		return errors.New("the status answer is for another request")
	}
	if st.BatchID == "" {
		if st.Receipt == nil {
			return errors.New("the approved request carries no receipt")
		}
		return receipt.Verify(s.ReceiptKey, *st.Receipt, receipt.Want{
			RequestID: ap.ID, Kind: api.KindEmailSend, PayloadSHA256: ap.PayloadSHA256, RPID: s.RPID, Now: s.now(),
		})
	}
	return s.verifyViaBatch(ctx, ap, st.BatchID)
}

// verifyViaBatch verifies a request that was approved inside a batch: the
// batch's receipt must verify against the batch's stored request and the list
// it finally approved, and that list must contain this request with its stored
// payload hash.
func (s *Service) verifyViaBatch(ctx context.Context, ap store.Approval, batchID string) error {
	local, err := s.Store.GetApproval(ctx, batchID)
	if err != nil || local.Owner != ap.Owner || local.Kind != store.KindEmailSendBatch || local.AccountID != ap.AccountID {
		return errors.New("the request names a batch moose did not create for this account")
	}
	bst, err := s.Approver.Status(ctx, batchID)
	if err != nil {
		return err
	}
	if bst.RequestID != batchID || (bst.Status != "approved" && bst.Status != "consumed") || bst.Receipt == nil {
		return errors.New("the batch is not approved")
	}
	canon, err := api.Canonical(bst.Payload)
	if err != nil {
		return err
	}
	sha := api.SHA256(canon)
	if err := receipt.Verify(s.ReceiptKey, *bst.Receipt, receipt.Want{
		RequestID: batchID, Kind: api.KindEmailSendBatch, PayloadSHA256: sha, RPID: s.RPID, Now: s.now(),
	}); err != nil {
		return err
	}
	approved, err := api.ParsePayload(api.KindEmailSendBatch, canon)
	if err != nil || approved.Batch == nil {
		return errors.New("the approved batch payload is not valid")
	}
	orig, err := api.ParsePayload(api.KindEmailSendBatch, local.Payload)
	if err != nil || orig.Batch == nil {
		return errors.New("the stored batch payload is not valid")
	}
	b := approved.Batch
	if b.Owner != orig.Batch.Owner || b.AccountID != orig.Batch.AccountID || b.FromAddress != orig.Batch.FromAddress {
		return errors.New("the approved batch is for another account")
	}
	originally := map[string]string{}
	for _, it := range orig.Batch.Items {
		originally[it.RequestID] = it.PayloadSHA256
	}
	in := false
	for _, it := range b.Items {
		if originally[it.RequestID] != it.PayloadSHA256 {
			return errors.New("the approved batch lists an item moose did not request")
		}
		if it.RequestID == ap.ID {
			in = it.PayloadSHA256 == ap.PayloadSHA256
		}
	}
	if !in {
		return errors.New("the approved batch does not include this request")
	}
	return nil
}

// statusBatch reports a batch and dispatches each of its messages
// individually, under the hourly cap and the kill switch, within a time budget.
func (s *Service) statusBatch(ctx context.Context, ap store.Approval) (StatusOut, error) {
	orig, err := api.ParsePayload(api.KindEmailSendBatch, ap.Payload)
	if err != nil || orig.Batch == nil {
		return StatusOut{}, errf(CodeInternal, "the stored batch is not valid")
	}
	out := StatusOut{ItemStatus: ItemStatus{RequestID: ap.ID, AccountID: ap.AccountID, Status: StatusPending}}
	deadline := s.now().Add(s.batchBudget())
	allDone := true
	for _, it := range orig.Batch.Items {
		if !s.now().Before(deadline) {
			out.Items = append(out.Items, ItemStatus{RequestID: it.RequestID, Status: StatusQueued, Note: "Call email_send_status again to continue."})
			allDone = false
			continue
		}
		full, err := s.Status(ctx, ap.Owner, it.RequestID)
		item := full.ItemStatus
		if err != nil {
			item = ItemStatus{RequestID: it.RequestID, Status: "error", Note: err.Error()}
		}
		out.Items = append(out.Items, item)
		if !terminal(item.Status) && item.Status != StatusDenied && item.Status != StatusExpired {
			allDone = false
		}
	}
	switch {
	case allDone:
		out.Status = "done"
		out.Note = "Every message in the batch has been resolved."
		_, _ = s.Store.TransitionApproval(ctx, ap.ID, []string{store.ApprovalPending}, store.ApprovalConsumed, false)
		_, _ = s.Approver.Consume(ctx, ap.ID, ap.ID)
	default:
		out.Status = "in_progress"
		allPending := true
		for _, it := range out.Items {
			if it.Status != StatusPending {
				allPending = false
			}
		}
		if allPending {
			out.Status = StatusPending
			out.ApprovalURL = ap.ApprovalURL
			out.Note = "Waiting for the passkey approval of the batch."
		}
	}
	return out, nil
}

// pushOutcomes sends the outbox rows of one request: sequence 0 (a report made
// before any ledger row) up to the ledger's current sequence.
func (s *Service) pushOutcomes(ctx context.Context, requestID string) {
	if s.Outbox == nil {
		return
	}
	var upTo int64
	if row, err := s.Store.GetSend(ctx, requestID); err == nil {
		upTo = row.Seq
	}
	s.Outbox.Drain(ctx, requestID, upTo)
}

// reportEarly queues a failed outcome for an approval that was refused before
// the ledger claimed it (receipt invalid, blocked, rate limited). A later send
// that does go through reports a higher outcome, which replaces it. The
// approver page reads sequence 0 with reason "rate_limited" or "blocked" as
// retryable (nothing was claimed, the same approval can still be sent) and any
// other early reason as terminal, so those two strings are a contract.
func (s *Service) reportEarly(ctx context.Context, requestID, reason string) {
	row := store.OutboxRow{RequestID: requestID, Seq: 0, State: store.PushFailed, Reason: reason}
	if err := s.Store.EnqueueOutcome(ctx, row, s.now()); err != nil {
		s.logf("queue an outcome", "request", requestID, "err", err.Error())
	}
}
