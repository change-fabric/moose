package pages

import (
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
// claims it, then sending, sent or failed. waiting_for_enable and retrying are
// reserved for the send-on-approval phase.
const (
	ExecWaitingForAgent  = "waiting_for_agent"
	ExecWaitingForEnable = "waiting_for_enable"
	ExecSending          = "sending"
	ExecSent             = "sent"
	ExecFailed           = "failed"
	ExecRetrying         = "retrying"
)

// execution is the execution value of req, or "" when the request is not an
// approved send (a pending, denied or expired request, or another kind).
func execution(req store.Request) string {
	if req.Kind != api.KindEmailSend && req.Kind != api.KindEmailSendBatch {
		return ""
	}
	if req.Status != store.StatusApproved && req.Status != store.StatusConsumed {
		return ""
	}
	switch req.Outcome {
	case store.OutcomeSent:
		return ExecSent
	case store.OutcomeFailed, store.OutcomeUncertain, store.OutcomeExpired:
		return ExecFailed
	case store.OutcomeExecuting:
		return ExecSending
	}
	if req.Status == store.StatusConsumed {
		return ExecSending
	}
	return ExecWaitingForAgent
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
	if ex := execution(req); ex != "" {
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
