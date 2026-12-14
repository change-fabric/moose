package pages

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/change-fabric/moose/internal/approver/api"
	"github.com/change-fabric/moose/internal/approver/store"
	"github.com/change-fabric/moose/internal/mcpkit"
)

// StateRetryAfter is how long a watcher should wait before asking again
// while a request is pending. The server answers at once instead of holding a
// long poll: the account shares 10 Lambda concurrency slots, so a held request
// per open approval can starve everything else, and an owner's passkey tap
// takes far longer than this anyway.
const StateRetryAfter = mcpkit.WatchIntervalSeconds

// legacyWait is the hold for any valid ?wait, whatever N is, from older
// watchers that loop without sleeping: a full hold keeps such a loop to about
// one call per 5 s even at wait=1, and reading only at both ends keeps it to
// two reads.
const legacyWait = StateRetryAfter * time.Second

// Execution values report what became of an approved send, so a page can
// follow it without the owner returning to the chat. The approver knows only
// what the send path reported: waiting_for_agent until the agent's status call
// claims it, then sending, sent, failed or uncertain. uncertain means the send
// may have gone out (a provider timeout after dispatch, or a sent copy that did
// not match): the owner checks Sent and nothing is ever retried. retrying means
// an early refusal (the hourly cap, a temporary send block) left the request
// unclaimed, so the same approval can still be sent. waiting_for_enable is
// reserved for the send-on-approval phase. would_send is terminal: live sending
// is switched off (email.send.live is false), so the approval was consumed and
// nothing was sent.
const (
	ExecWaitingForAgent  = "waiting_for_agent"
	ExecWaitingForEnable = "waiting_for_enable"
	ExecSending          = "sending"
	ExecSent             = "sent"
	ExecFailed           = "failed"
	ExecUncertain        = "uncertain"
	ExecWouldSend        = "would_send"
	ExecExpired          = "expired"
	ExecRetrying         = "retrying"
)

// execution is the execution value of req, or "" when the request is not an
// approved send (a pending, denied or expired request, or another kind).
func execution(req store.Request, now time.Time) string {
	if req.Kind != api.KindEmailSend && req.Kind != api.KindEmailSendBatch {
		return ""
	}
	if req.Status != store.StatusApproved && req.Status != store.StatusConsumed {
		return ""
	}
	// An approved request nobody consumed stops being sendable when its
	// receipt lapses, whether it was never claimed or an early refusal left it
	// retryable. The page must not promise a send that can no longer happen.
	// A consumed request already used its receipt, so expiry does not apply.
	lapsed := req.Status == store.StatusApproved && req.ApprovalExpires != nil && !now.Before(*req.ApprovalExpires)
	switch req.Outcome {
	case store.OutcomeSent:
		return ExecSent
	case store.OutcomeUncertain:
		return ExecUncertain
	case store.OutcomeWouldSend:
		return ExecWouldSend
	case store.OutcomeFailed:
		// Sequence 0 is a refusal made before the ledger claimed the send
		// (reportEarly in sendflow). Only the reasons that clear on their own are
		// retryable; an invalid receipt stays terminal.
		if req.OutcomeSeq == 0 && (req.OutcomeReason == "rate_limited" || req.OutcomeReason == "blocked") {
			if lapsed {
				return ExecExpired
			}
			return ExecRetrying
		}
		return ExecFailed
	case store.OutcomeExpired:
		return ExecExpired
	case store.OutcomeExecuting:
		return ExecSending
	}
	if lapsed {
		return ExecExpired
	}
	if req.Status == store.StatusConsumed {
		return ExecSending
	}
	return ExecWaitingForAgent
}

// batchExecution folds the executions of a batch's kept children into the
// parent's: any uncertain is uncertain; otherwise any child still going
// (sending, retrying) is sending; otherwise any failed is failed; all sent is
// sent; children none of which has started wait for the agent.
func batchExecution(children []string) string {
	has := map[string]bool{}
	for _, c := range children {
		has[c] = true
	}
	switch {
	case has[ExecUncertain]:
		return ExecUncertain
	case has[ExecSending] || has[ExecRetrying]:
		return ExecSending
	case has[ExecWaitingForAgent] && len(has) > 1:
		return ExecSending
	case has[ExecFailed]:
		return ExecFailed
	case has[ExecExpired] && len(has) > 1 && !has[ExecWaitingForAgent]:
		return ExecFailed // some went out or were dry-run, the rest lapsed
	case has[ExecExpired]:
		return ExecExpired
	case has[ExecWaitingForAgent]:
		return ExecWaitingForAgent
	case has[ExecWouldSend] && !has[ExecSent]:
		return ExecWouldSend
	}
	return ExecSent
}

// executionOf is execution, except that a batch is judged by its children: the
// send path reports outcomes against each child request, never the parent.
func (s *Server) executionOf(ctx context.Context, req store.Request) string {
	ex := execution(req, s.now())
	if ex == "" || req.Kind != api.KindEmailSendBatch {
		return ex
	}
	h, err := s.Store.Hydrate(ctx, req)
	if err != nil {
		return ex
	}
	parsed, err := api.ParsePayload(api.KindEmailSendBatch, h.Payload)
	if err != nil || parsed.Batch == nil {
		return ex
	}
	var kids []string
	for _, it := range parsed.Batch.Items {
		c, err := s.Store.GetRequest(ctx, it.RequestID)
		if errors.Is(err, store.ErrNotFound) {
			continue // past retention: nothing more to learn from it
		}
		if err != nil {
			return ex
		}
		if k := execution(c, s.now()); k != "" {
			kids = append(kids, k)
		}
	}
	if len(kids) == 0 {
		return ex
	}
	return batchExecution(kids)
}

func stateJSON(w http.ResponseWriter, code int, v map[string]string) {
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// state answers GET /approve/r/{id}/state with the request state only, never
// its content, so an agent can watch an approval without the API secret.
func (s *Server) state(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	req, ok := s.readState(w, r)
	if !ok {
		return
	}
	if n, err := strconv.Atoi(r.URL.Query().Get("wait")); err == nil && n > 0 && req.Status == store.StatusPending {
		t := time.NewTimer(legacyWait)
		select {
		case <-r.Context().Done():
			t.Stop()
			return
		case <-t.C:
		}
		if req, ok = s.readState(w, r); !ok {
			return
		}
	}
	body := map[string]string{"state": req.Status}
	if ex := s.executionOf(r.Context(), req); ex != "" {
		body["execution"] = ex
	}
	if req.Status == store.StatusPending {
		w.Header().Set("Retry-After", strconv.Itoa(StateRetryAfter))
	}
	stateJSON(w, http.StatusOK, body)
}

func (s *Server) readState(w http.ResponseWriter, r *http.Request) (store.Request, bool) {
	req, err := s.Store.Fresh(r.Context(), r.PathValue("id"), s.now())
	if errors.Is(err, store.ErrNotFound) {
		stateJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
		return req, false
	}
	if err != nil {
		s.logf("state", err)
		stateJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return req, false
	}
	return req, true
}
