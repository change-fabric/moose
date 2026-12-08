package pages

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/change-fabric/moose/internal/approver/store"
)

// maxStateWait keeps a long poll under the 25 second approver duration alarm
// (deploy/terraform/email/alarms.tf), well inside the 29 second API limit.
const maxStateWait = 20 * time.Second

func stateJSON(w http.ResponseWriter, code int, v map[string]string) {
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// state answers GET /approve/r/{id}/state with the request state only, never
// its content, so an agent can watch an approval without the API secret. With
// ?wait=N it holds the request up to N seconds (capped at 20) until the state
// leaves pending.
func (s *Server) state(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	var wait time.Duration
	if v := r.URL.Query().Get("wait"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			stateJSON(w, http.StatusBadRequest, map[string]string{"error": "wait must be a whole number of seconds"})
			return
		}
		wait = min(time.Duration(n)*time.Second, maxStateWait)
	}
	every := s.PollInterval
	if every <= 0 {
		every = time.Second
	}
	deadline := time.Now().Add(wait)
	for {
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
		left := time.Until(deadline)
		if req.Status != store.StatusPending || left <= 0 {
			stateJSON(w, http.StatusOK, map[string]string{"state": req.Status})
			return
		}
		t := time.NewTimer(min(every, left))
		select {
		case <-r.Context().Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}
