// Package agentinbox is a small shared inbox for coding agents run by a few
// trusted parties: role-keyed messages read by cursor, and named documents
// whose latest version any party can read. Each party signs requests with its own HMAC secret.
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
	"strconv"
	"time"
)

// Size limits. DynamoDB caps an item at 400 KB, so a doc stays well under it.
const (
	MaxMessageBytes = 64 << 10
	MaxDocBytes     = 256 << 10
	MaxPollLimit    = 100
	defaultPoll     = 50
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

// Store persists messages and docs.
type Store interface {
	PutMessage(ctx context.Context, m Message) (Message, error)
	Messages(ctx context.Context, role, since string, limit int) ([]Message, error)
	PutDoc(ctx context.Context, d Doc) (Doc, error)
	LatestDoc(ctx context.Context, name string) (Doc, error)
}

// ErrNotFound is returned by a Store for a missing doc.
var ErrNotFound = errors.New("not found")

// Handler serves the inbox API.
type Handler struct {
	store  Store
	secrets map[string][]byte // party -> signing secret
	now     func() time.Time
	log    *slog.Logger
	mux    *http.ServeMux
}

// New builds a Handler. secrets maps a party name to its signing secret;
// secrets under 32 bytes are ignored so an unset secret can never authenticate.
func New(store Store, secrets map[string]string, log *slog.Logger) *Handler {
	h := &Handler{store: store, secrets: map[string][]byte{}, now: time.Now, log: log, mux: http.NewServeMux()}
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

// MaxSkew is how far a request timestamp may drift from the server clock.
const MaxSkew = 5 * time.Minute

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
func Sign(secret []byte, method, path, ts string, body []byte) string {
	bh := sha256.Sum256(body)
	m := hmac.New(sha256.New, secret)
	_, _ = io.WriteString(m, method+"|"+path+"|"+ts+"|"+hex.EncodeToString(bh[:]))
	return hex.EncodeToString(m.Sum(nil))
}

// authenticate checks X-Inbox-Party, X-Inbox-Timestamp (unix seconds) and
// X-Inbox-Signature against that party's secret in constant time. It buffers
// the body (capped) so the handler can read it again.
func (h *Handler) authenticate(r *http.Request) string {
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
	body, err := io.ReadAll(io.LimitReader(r.Body, MaxDocBytes+1))
	if err != nil {
		return ""
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	want := Sign(secret, r.Method, CanonicalTarget(r.URL), ts, body)
	if !hmac.Equal([]byte(want), []byte(r.Header.Get("X-Inbox-Signature"))) {
		return ""
	}
	return party
}

// ServeHTTP authenticates, routes, and logs one line with no content.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
	party := h.authenticate(r)
	if party == "" {
		writeJSON(rec, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
	} else {
		h.mux.ServeHTTP(rec, r.WithContext(context.WithValue(r.Context(), partyKey{}, party)))
	}
	_, route := h.mux.Handler(r)
	if route == "" {
		route = "unmatched"
	}
	h.log.Info("request", "method", r.Method, "route", route, "status", rec.status, "party", party)
}

func (h *Handler) postMessage(w http.ResponseWriter, r *http.Request) {
	role := r.PathValue("role")
	if !nameRE.MatchString(role) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_role"})
		return
	}
	raw, ok := readLimited(w, r, MaxMessageBytes)
	if !ok {
		return
	}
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
	raw, ok := readLimited(w, r, MaxDocBytes)
	if !ok {
		return
	}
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

func readLimited(w http.ResponseWriter, r *http.Request, max int64) ([]byte, bool) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, max+1))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_body"})
		return nil, false
	}
	if int64(len(raw)) > max {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "too_large", "max_bytes": max})
		return nil, false
	}
	return raw, true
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
