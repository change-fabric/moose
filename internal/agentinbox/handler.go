// Package agentinbox is a small shared inbox for coding agents run by a few
// trusted parties: role-keyed messages read by cursor, and named documents
// whose latest version any party can read. Each party signs requests with its
// own HMAC secret; a Policy limits which roles a party reads and which docs it
// writes.
package agentinbox

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"time"
)

// Limits. Every request body, message or doc, is capped at MaxBodyBytes.
const (
	MaxBodyBytes = 64 << 10
	MaxPollLimit = 100
	defaultPoll  = 50
	// MaxSkew is how far a request timestamp may drift from the server clock,
	// and how long a seen signature is remembered.
	MaxSkew = 5 * time.Minute
)

var nameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// Message is one item in a role's inbox.
type Message struct {
	Role    string    `json:"role"`
	Cursor  string    `json:"cursor"`
	From    string    `json:"from"`
	Subject string    `json:"subject"`
	Body    string    `json:"body"`
	Created time.Time `json:"created"`
}

// Doc is one version of a named document.
type Doc struct {
	Name      string    `json:"name"`
	Version   string    `json:"version"`
	UpdatedBy string    `json:"updated_by"`
	Updated   time.Time `json:"updated"`
	Body      string    `json:"-"`
}

// Store persists messages, docs and seen signatures.
type Store interface {
	PutMessage(ctx context.Context, m Message) (Message, error)
	Messages(ctx context.Context, role, since string, limit int) ([]Message, error)
	PutDoc(ctx context.Context, d Doc) (Doc, error)
	LatestDoc(ctx context.Context, name string) (Doc, error)
	// ClaimNonce records key until ttl passes; ErrReplay if already recorded.
	ClaimNonce(ctx context.Context, key string, ttl time.Duration) error
}

var (
	// ErrNotFound is returned by a Store for a missing doc.
	ErrNotFound = errors.New("not found")
	// ErrReplay is returned by ClaimNonce for a key already seen.
	ErrReplay = errors.New("replay")
)

// Policy is an optional authorization allow-list, loaded from INBOX_POLICY.
// The inbox is open among parties by default: a party with no read entry may
// poll every role, and a doc with no doc_write entry (and no "*" entry) may be
// written by every party.
//
//	read:      party -> roles it may poll ("*" for all)
//	doc_write: doc name -> parties that may write it ("*" key for other docs)
//
// Any authenticated party may send to any role and read any doc.
type Policy struct {
	Read     map[string][]string `json:"read"`
	DocWrite map[string][]string `json:"doc_write"`
}

// CanRead reports whether party may poll role.
func (p Policy) CanRead(party, role string) bool {
	roles, listed := p.Read[party]
	return !listed || slices.Contains(roles, "*") || slices.Contains(roles, role)
}

// CanWriteDoc reports whether party may write doc name.
func (p Policy) CanWriteDoc(party, name string) bool {
	writers, listed := p.DocWrite[name]
	if !listed {
		writers, listed = p.DocWrite["*"]
	}
	return !listed || slices.Contains(writers, party)
}

// Handler serves the inbox API.
type Handler struct {
	store   Store
	secrets map[string][]byte // party -> signing secret
	policy  Policy
	now     func() time.Time
	log     *slog.Logger
	mux     *http.ServeMux
}

// New builds a Handler. secrets maps a party name to its signing secret;
// secrets under 32 bytes are ignored so an unset secret can never authenticate.
func New(store Store, secrets map[string]string, policy Policy, log *slog.Logger) *Handler {
	h := &Handler{store: store, secrets: map[string][]byte{}, policy: policy, now: time.Now, log: log, mux: http.NewServeMux()}
	for party, sec := range secrets {
		if len(sec) >= 32 {
			h.secrets[party] = []byte(sec)
		}
	}
	h.mux.HandleFunc("POST /messages/{role}", h.postMessage)
	h.mux.HandleFunc("GET /messages/{role}", h.getMessages)
	h.mux.HandleFunc("PUT /docs/{name}", h.putDoc)
	h.mux.HandleFunc("GET /docs/{name}", h.getDoc)
	h.mux.HandleFunc("GET /whoami", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"party": partyOf(r)})
	})
	return h
}

type partyKey struct{}

func partyOf(r *http.Request) string { s, _ := r.Context().Value(partyKey{}).(string); return s }

// CanonicalTarget is the path plus, when present, "?" and the query re-encoded
// with keys sorted (url.Values.Encode), so the query is signed too.
func CanonicalTarget(u *url.URL) string {
	if q := u.Query().Encode(); q != "" {
		return u.Path + "?" + q
	}
	return u.Path
}

// Sign returns the hex HMAC-SHA256 of method|target|ts|hex(sha256(body)),
// where target is CanonicalTarget.
func Sign(secret []byte, method, target, ts string, body []byte) string {
	bh := sha256.Sum256(body)
	m := hmac.New(sha256.New, secret)
	_, _ = io.WriteString(m, method+"|"+target+"|"+ts+"|"+hex.EncodeToString(bh[:]))
	return hex.EncodeToString(m.Sum(nil))
}

// authenticate checks X-Inbox-Party, X-Inbox-Timestamp (unix seconds) and
// X-Inbox-Signature against that party's secret in constant time.
func (h *Handler) authenticate(r *http.Request, body []byte) string {
	party := r.Header.Get("X-Inbox-Party")
	secret, ok := h.secrets[party]
	ts := r.Header.Get("X-Inbox-Timestamp")
	n, err := strconv.ParseInt(ts, 10, 64)
	if !ok || err != nil {
		return ""
	}
	if d := h.now().Sub(time.Unix(n, 0)); d > MaxSkew || d < -MaxSkew {
		return ""
	}
	want := Sign(secret, r.Method, CanonicalTarget(r.URL), ts, body)
	if !hmac.Equal([]byte(want), []byte(r.Header.Get("X-Inbox-Signature"))) {
		return ""
	}
	return party
}

// ServeHTTP size-checks, authenticates, rejects replays, routes, and logs one
// line with no content.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
	party := h.serve(rec, r)
	_, route := h.mux.Handler(r)
	if route == "" {
		route = "unmatched"
	}
	h.log.Info("request", "method", r.Method, "route", route, "status", rec.status, "party", party)
}

func (h *Handler) serve(w http.ResponseWriter, r *http.Request) string {
	if r.ContentLength > MaxBodyBytes {
		tooLarge(w)
		return ""
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, MaxBodyBytes+1))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_body"})
		return ""
	}
	if len(body) > MaxBodyBytes {
		tooLarge(w)
		return ""
	}
	party := h.authenticate(r, body)
	if party == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return ""
	}
	sig := sha256.Sum256([]byte(r.Header.Get("X-Inbox-Signature")))
	switch err := h.store.ClaimNonce(r.Context(), hex.EncodeToString(sig[:]), MaxSkew); {
	case errors.Is(err, ErrReplay):
		writeJSON(w, http.StatusConflict, map[string]string{"error": "replay"})
		return party
	case err != nil:
		h.fail(w, err)
		return party
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	h.mux.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), partyKey{}, party)))
	return party
}

func tooLarge(w http.ResponseWriter) {
	writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "too_large", "max_bytes": MaxBodyBytes})
}

func forbidden(w http.ResponseWriter) {
	writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
}

func (h *Handler) postMessage(w http.ResponseWriter, r *http.Request) {
	role := r.PathValue("role")
	if !nameRE.MatchString(role) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_role"})
		return
	}
	raw, _ := io.ReadAll(r.Body)
	var in struct {
		Subject string `json:"subject"`
		Body    string `json:"body"`
	}
	if err := json.Unmarshal(raw, &in); err != nil || in.Subject == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_message", "hint": `JSON {"subject":"...","body":"..."}`})
		return
	}
	m, err := h.store.PutMessage(r.Context(), Message{Role: role, From: partyOf(r), Subject: in.Subject, Body: in.Body})
	if err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, m)
}

func (h *Handler) getMessages(w http.ResponseWriter, r *http.Request) {
	role := r.PathValue("role")
	if !nameRE.MatchString(role) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_role"})
		return
	}
	if !h.policy.CanRead(partyOf(r), role) {
		forbidden(w)
		return
	}
	limit := defaultPoll
	if s := r.URL.Query().Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > MaxPollLimit {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_limit"})
			return
		}
		limit = n
	}
	since := r.URL.Query().Get("since")
	msgs, err := h.store.Messages(r.Context(), role, since, limit)
	if err != nil {
		h.fail(w, err)
		return
	}
	next := since
	if len(msgs) > 0 {
		next = msgs[len(msgs)-1].Cursor
	}
	if msgs == nil {
		msgs = []Message{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"messages": msgs, "cursor": next})
}

func (h *Handler) putDoc(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !nameRE.MatchString(name) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_name"})
		return
	}
	if !h.policy.CanWriteDoc(partyOf(r), name) {
		forbidden(w)
		return
	}
	raw, _ := io.ReadAll(r.Body)
	d, err := h.store.PutDoc(r.Context(), Doc{Name: name, UpdatedBy: partyOf(r), Body: string(raw)})
	if err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

func (h *Handler) getDoc(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !nameRE.MatchString(name) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_name"})
		return
	}
	d, err := h.store.LatestDoc(r.Context(), name)
	if errors.Is(err, ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
		return
	}
	if err != nil {
		h.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Doc-Version", d.Version)
	w.Header().Set("X-Doc-Updated-By", d.UpdatedBy)
	w.Header().Set("X-Doc-Updated", d.Updated.UTC().Format(time.RFC3339))
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, d.Body)
}

func (h *Handler) fail(w http.ResponseWriter, err error) {
	h.log.Error("store", "err", err)
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) { s.status = code; s.ResponseWriter.WriteHeader(code) }
