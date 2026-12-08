package session

import (
	"bytes"
	"context"
	"crypto/hmac"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/change-fabric/moose/internal/approver/api"
)

// ServicePrefix is where moose-email serves the revocation API to the approver.
// The route lives under /connect/, which ingress already sends to moose-email.
const ServicePrefix = "/connect/api/internal/sessions/"

// RemoteTimeout bounds one call; a slower answer counts as unreachable.
const RemoteTimeout = 3 * time.Second

const maxServiceBody = 1 << 10

// Remote is the approver's view of the revocation record: HMAC calls to
// moose-email, signed with service_hmac. Nothing is cached between calls.
type Remote struct {
	BaseURL string
	Secret  []byte
	HTTP    *http.Client
	Now     func() time.Time
}

func (c *Remote) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Remote) do(ctx context.Context, method, sid, suffix string, in, out any) error {
	var body []byte
	if in != nil {
		body, _ = json.Marshal(in)
	}
	u, err := url.JoinPath(c.BaseURL, ServicePrefix, sid, suffix)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, RemoteTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, u, bytes.NewReader(body))
	if err != nil {
		return err
	}
	ts := c.now().Unix()
	req.Header.Set(api.HeaderTimestamp, strconv.FormatInt(ts, 10))
	req.Header.Set(api.HeaderSignature, api.Sign(c.Secret, method, req.URL.RequestURI(), ts, body))
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: RemoteTimeout}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxServiceBody))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("session service answered %d", resp.StatusCode)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("session service answer is not JSON: %w", err)
		}
	}
	return nil
}

type revokedAnswer struct {
	Revoked *bool `json:"revoked"`
}

// Revoked asks moose-email whether sid is revoked. Any failure is an error.
func (c *Remote) Revoked(ctx context.Context, sid string) (bool, error) {
	if !ValidSID(sid) {
		return false, ErrInvalid
	}
	var a revokedAnswer
	if err := c.do(ctx, http.MethodGet, sid, "", nil, &a); err != nil {
		return false, err
	}
	if a.Revoked == nil {
		return false, fmt.Errorf("session service answer has no revoked field")
	}
	return *a.Revoked, nil
}

// Revoke asks moose-email to write the revocation row for sid.
func (c *Remote) Revoke(ctx context.Context, sid string, until time.Time) error {
	if !ValidSID(sid) {
		return ErrInvalid
	}
	return c.do(ctx, http.MethodPost, sid, "revoke", map[string]int64{"until": until.Unix()}, nil)
}

// ServiceHandler is moose-email's side: the HMAC API the approver calls.
//
//	GET  /connect/api/internal/sessions/{sid}         -> {"revoked": bool}
//	POST /connect/api/internal/sessions/{sid}/revoke  {"until": unix}
//
// rev is the local store; its reads are strongly consistent.
func ServiceHandler(rev Revocations, secret []byte, now func() time.Time, log *slog.Logger) http.Handler {
	if now == nil {
		now = time.Now
	}
	if log == nil {
		log = slog.Default()
	}
	h := &service{rev: rev, secret: secret, now: now, log: log}
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+ServicePrefix+"{sid}", h.get)
	mux.HandleFunc("POST "+ServicePrefix+"{sid}/revoke", h.revoke)
	return mux
}

type service struct {
	rev    Revocations
	secret []byte
	now    func() time.Time
	log    *slog.Logger
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// verify checks the HMAC headers like the approver's service API does and
// returns the body.
func (s *service) verify(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxServiceBody))
	ts, terr := strconv.ParseInt(r.Header.Get(api.HeaderTimestamp), 10, 64)
	if err != nil || terr != nil || len(s.secret) == 0 {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return nil, false
	}
	if d := s.now().Sub(time.Unix(ts, 0)); d > api.MaxSkew || d < -api.MaxSkew {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return nil, false
	}
	want := api.Sign(s.secret, r.Method, r.URL.RequestURI(), ts, body)
	if !hmac.Equal([]byte(want), []byte(strings.ToLower(r.Header.Get(api.HeaderSignature)))) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return nil, false
	}
	return body, true
}

func (s *service) get(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.verify(w, r); !ok {
		return
	}
	sid := r.PathValue("sid")
	if !ValidSID(sid) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_sid"})
		return
	}
	revoked, err := s.rev.Revoked(r.Context(), sid)
	if err != nil {
		s.log.Error("workspace session: revocation read failed", "err", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "unavailable"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"revoked": revoked})
}

func (s *service) revoke(w http.ResponseWriter, r *http.Request) {
	body, ok := s.verify(w, r)
	if !ok {
		return
	}
	sid := r.PathValue("sid")
	var in struct {
		Until int64 `json:"until"`
	}
	if !ValidSID(sid) || json.Unmarshal(body, &in) != nil || in.Until <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_request"})
		return
	}
	// A revocation never outlives the longest session by more than a day.
	until := time.Unix(in.Until, 0)
	if max := s.now().Add(AbsoluteTTL + 24*time.Hour); until.After(max) {
		until = max
	}
	if err := s.rev.Revoke(r.Context(), sid, until); err != nil {
		s.log.Error("workspace session: revocation write failed", "err", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "unavailable"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"revoked": true})
}

// StoreRevocations adapts the moose-email store's WSREV rows to Revocations.
type StoreRevocations struct {
	Store interface {
		RevokeWorkspaceSession(ctx context.Context, sid string, until time.Time) error
		WorkspaceSessionRevoked(ctx context.Context, sid string) (bool, error)
	}
}

func (s StoreRevocations) Revoked(ctx context.Context, sid string) (bool, error) {
	return s.Store.WorkspaceSessionRevoked(ctx, sid)
}

func (s StoreRevocations) Revoke(ctx context.Context, sid string, until time.Time) error {
	return s.Store.RevokeWorkspaceSession(ctx, sid, until)
}
