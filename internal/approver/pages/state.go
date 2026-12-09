package pages

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/change-fabric/moose/internal/approver/store"
)

// StateRetryAfter is how long a watcher should wait before asking again
// while a request is pending. The server answers at once instead of holding a
// long poll: the account shares 10 Lambda concurrency slots, so a held request
// per open approval can starve everything else, and an owner's passkey tap
// takes far longer than this anyway.
const StateRetryAfter = 5

func stateJSON(w http.ResponseWriter, code int, v map[string]string) {
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// state answers GET /approve/r/{id}/state with the request state only, never
// its content, so an agent can watch an approval without the API secret. It
// reads the store once and never holds the request; ?wait from older
// watchers is ignored.
func (s *Server) state(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	req, err := s.Store.Fresh(r.Context(), r.PathValue("id"), s.now())
	if errors.Is(err, store.ErrNotFound) {
		stateJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
		return
	}
	if err != nil {
		s.logf("state", err)
		stateJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	if req.Status == store.StatusPending {
		w.Header().Set("Retry-After", strconv.Itoa(StateRetryAfter))
	}
	stateJSON(w, http.StatusOK, map[string]string{"state": req.Status})
}
