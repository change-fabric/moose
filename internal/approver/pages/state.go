package pages

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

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
	if req.Status == store.StatusPending {
		w.Header().Set("Retry-After", strconv.Itoa(StateRetryAfter))
	}
	stateJSON(w, http.StatusOK, map[string]string{"state": req.Status})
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
