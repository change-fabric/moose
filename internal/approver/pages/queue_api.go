package pages

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	estore "github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/approver/api"
	"github.com/change-fabric/moose/internal/approver/receipt"
	"github.com/change-fabric/moose/internal/approver/selectlink"
	"github.com/change-fabric/moose/internal/approver/store"
	"github.com/change-fabric/moose/internal/approver/view"
	"github.com/change-fabric/moose/internal/approver/webauthn"
	"github.com/change-fabric/moose/internal/workspace/session"
)

// The approvals workspace's JSON API, under /approve/queue/api/. Every call
// needs the shared workspace session; every POST also needs the header CSRF
// token (X-CSRF-Token against the moose_csrf cookie), the Origin and
// Sec-Fetch-Site: same-origin. Nothing here names a mail provider: a request
// is whatever its ApprovalView says it is.

const (
	apiPrefix = "/approve/queue/api/"
	// historyPage is how many history entries one page holds.
	historyPage = 50
	// maxCursor bounds the history cursor a client may send.
	maxCursor = 128
)

func (s *Server) queueAPI(mux *http.ServeMux) {
	mux.HandleFunc("GET "+apiPrefix+"queue", s.apiQueue)
	mux.HandleFunc("GET "+apiPrefix+"version", s.apiVersion)
	mux.HandleFunc("GET "+apiPrefix+"history", s.apiHistory)
	mux.HandleFunc("GET "+apiPrefix+"history/{id}", s.apiHistoryItem)
	mux.HandleFunc("POST "+apiPrefix+"bulk/begin", s.apiBulkBegin)
	mux.HandleFunc("POST "+apiPrefix+"bulk/finish", s.apiBulkFinish)
}

// apiAuth answers 401 unless r carries the owner's live workspace session and,
// for a POST, 403 unless the CSRF checks pass.
func (s *Server) apiAuth(w http.ResponseWriter, r *http.Request) bool {
	if !s.queueAuthed(w, r) {
		jsonErr(w, http.StatusUnauthorized, "signed_out", "Sign in with your passkey to continue.")
		return false
	}
	if err := session.CheckJSONCSRF(r, s.Origin); err != nil {
		jsonErr(w, http.StatusForbidden, "csrf", "The request token was missing or did not match. Reload the page and try again.")
		return false
	}
	return true
}

const csrfPath = "/approve/queue/"

func (s *Server) csrfCookie(maxAge int, value string) *http.Cookie {
	return &http.Cookie{Name: session.CSRFCookieName, Value: value, Path: csrfPath, MaxAge: maxAge, HttpOnly: true,
		Secure: !s.InsecureCookies, SameSite: http.SameSiteStrictMode}
}

// csrfToken returns the double-submit token, minting the cookie when the
// browser has none.
func (s *Server) csrfToken(w http.ResponseWriter, r *http.Request) string {
	if c, err := r.Cookie(session.CSRFCookieName); err == nil && c.Value != "" {
		return c.Value
	}
	t := store.NewToken()
	http.SetCookie(w, s.csrfCookie(int(session.AbsoluteTTL/time.Second), t))
	return t
}

// queueItem is one pending approval in the queue.
type queueItem struct {
	*view.ApprovalView
	Created time.Time `json:"created"`
	// BatchChildOf names the pending batch this message belongs to. Such a
	// message is decided with its batch, never in a bulk approval.
	BatchChildOf string `json:"batch_child_of,omitempty"`
}

// batchChildren maps the id of every message of a pending batch to the batch.
func (s *Server) batchChildren(r *http.Request, open []store.Request, now time.Time) (map[string]string, error) {
	out := map[string]string{}
	for _, q := range open {
		if q.Kind != api.KindEmailSendBatch || q.Status != store.StatusPending || !now.Before(q.Expires) {
			continue
		}
		h, err := s.Store.Hydrate(r.Context(), q)
		if err != nil {
			return nil, err
		}
		p, err := api.ParsePayload(h.Kind, h.Payload)
		if err != nil {
			return nil, err
		}
		for _, it := range p.Batch.Items {
			out[it.RequestID] = q.ID
		}
	}
	return out, nil
}

// apiQueue lists the owner's pending approvals, each as its ApprovalView. A
// dashboard sign-in is never listed (A14). The version is read before the list,
// so a client that sees it change fetches again.
func (s *Server) apiQueue(w http.ResponseWriter, r *http.Request) {
	if !s.apiAuth(w, r) {
		return
	}
	ver, err := s.Store.Version(r.Context(), s.Owner)
	if err != nil {
		s.logf("queue api version", err)
		jsonErr(w, http.StatusInternalServerError, "internal", "")
		return
	}
	open, err := s.Store.ListOpen(r.Context(), s.Owner)
	if err != nil {
		s.logf("queue api list", err)
		jsonErr(w, http.StatusInternalServerError, "internal", "")
		return
	}
	now := s.now()
	kids, err := s.batchChildren(r, open, now)
	if err != nil {
		s.logf("queue api batches", err)
		jsonErr(w, http.StatusInternalServerError, "internal", "")
		return
	}
	items := []queueItem{}
	for _, q := range open {
		if q.Status != store.StatusPending || !now.Before(q.Expires) || q.Kind == api.KindDashboardSession {
			continue
		}
		v, err := view.Build(r.Context(), s.Store, q, now)
		if err != nil {
			s.logf("queue api view "+q.ID, err)
			continue
		}
		items = append(items, queueItem{ApprovalView: v, Created: q.Created.UTC(), BatchChildOf: kids[q.ID]})
	}
	resp := map[string]any{
		"version": ver, "now": now.UTC(), "csrf": s.csrfToken(w, r), "max_bulk": store.MaxBulk, "items": items,
	}
	if raw := r.URL.Query().Get("select"); raw != "" {
		resp["selection"] = s.selection(r, selectlink.Parse(raw), items)
	}
	jsonOut(w, http.StatusOK, resp)
}

// selectionEntry is what a one-link bundle (/approve/queue?select=a,b) finds
// for one id. The link only pre-selects: it approves nothing.
type selectionEntry struct {
	ID     string `json:"id"`
	Status string `json:"status"` // selected, not_pending or unknown
}

// selection reports each id of a bundle link: selected when it is one of the
// owner's pending items, not_pending when it is the owner's but no longer
// pending, unknown for everything else (another owner's id is not told apart
// from one that never existed).
func (s *Server) selection(r *http.Request, ids []string, items []queueItem) []selectionEntry {
	pending := map[string]bool{}
	for _, it := range items {
		pending[it.ID] = true
	}
	out := make([]selectionEntry, 0, len(ids))
	for _, id := range ids {
		st := "unknown"
		if pending[id] {
			st = "selected"
		} else if q, err := s.Store.GetRequest(r.Context(), id); err == nil && q.Owner == s.Owner {
			st = "not_pending"
		}
		out = append(out, selectionEntry{ID: id, Status: st})
	}
	return out
}

// apiVersion is one read of the owner's change counter and nothing else.
func (s *Server) apiVersion(w http.ResponseWriter, r *http.Request) {
	if !s.apiAuth(w, r) {
		return
	}
	ver, err := s.Store.Version(r.Context(), s.Owner)
	if err != nil {
		s.logf("version", err)
		jsonErr(w, http.StatusInternalServerError, "internal", "")
		return
	}
	jsonOut(w, http.StatusOK, map[string]int64{"version": ver})
}

// historyItem is one decided request: its metadata and, within content_days,
// its decrypted content as a view.
type historyItem struct {
	store.HistoryEntry
	ContentUntil     time.Time          `json:"content_until"`
	ContentAvailable bool               `json:"content_available"`
	View             *view.ApprovalView `json:"view,omitempty"`
	// TrustApplied names each trust change's result. The stored results are
	// hashed, so the addresses come from the sealed content and the list is
	// only there while that content is.
	TrustApplied []trustApplied `json:"trust_applied,omitempty"`
	// TrustResults shadows the embedded entry's hashed results so the browser
	// never receives them; it is always nil.
	TrustResults *struct{} `json:"trust_results,omitempty"`
}

type trustApplied struct {
	Address string `json:"address"`
	Result  string `json:"result,omitempty"`
}

// trustAppliedOf lists every trust change of the view with its stored result.
// A change no result matched keeps an empty result rather than a guessed one.
func trustAppliedOf(v *view.ApprovalView, results []estore.TrustResult) []trustApplied {
	if v == nil || v.Mail == nil || len(results) == 0 {
		return nil
	}
	by := make(map[string]string, len(results))
	for _, r := range results {
		by[r.AddressSHA256] = r.Result
	}
	var out []trustApplied
	for _, c := range v.Mail.TrustChanges {
		out = append(out, trustApplied{Address: c.Address, Result: by[estore.AddressSHA256(c.Address)]})
	}
	return out
}

func (s *Server) historyItem(r *http.Request, e store.HistoryEntry, now time.Time) (historyItem, error) {
	it := historyItem{HistoryEntry: e, ContentUntil: s.Store.ContentUntil(e).UTC()}
	// A request that lapsed before the sweep wrote that down is history as expired.
	if e.Status == store.StatusPending && !now.Before(e.Expires) {
		it.Status = store.StatusExpired
	}
	if !now.Before(it.ContentUntil) {
		return it, nil
	}
	req := e.RequestOf(s.Owner)
	payload, preview, err := s.Store.HistoryContent(r.Context(), req)
	if errors.Is(err, store.ErrNotFound) {
		return it, nil
	}
	if err != nil {
		return it, err
	}
	if len(payload) == 0 {
		return it, nil
	}
	v, err := view.BuildHistory(req, payload, preview, now)
	if err != nil {
		return it, err
	}
	it.View, it.ContentAvailable = v, true
	it.TrustApplied = trustAppliedOf(v, e.TrustResults)
	return it, nil
}

func notWorkspace(e store.HistoryEntry) bool { return e.Kind != api.KindDashboardSession }

// decided keeps what History is for: a request that was approved, denied or
// expired. One still waiting for the owner is in the Pending tab, not here.
func decided(now time.Time) func(store.HistoryEntry) bool {
	return func(e store.HistoryEntry) bool {
		return notWorkspace(e) && (e.Status != store.StatusPending || !now.Before(e.Expires))
	}
}

// apiHistory pages through decided requests, newest first.
func (s *Server) apiHistory(w http.ResponseWriter, r *http.Request) {
	if !s.apiAuth(w, r) {
		return
	}
	cursor := r.URL.Query().Get("cursor")
	if len(cursor) > maxCursor {
		jsonErr(w, http.StatusBadRequest, "bad_cursor", "")
		return
	}
	entries, next, err := s.Store.HistoryPage(r.Context(), s.Owner, cursor, historyPage, decided(s.now()))
	if err != nil {
		s.logf("history", err)
		jsonErr(w, http.StatusInternalServerError, "internal", "")
		return
	}
	now := s.now()
	items := make([]historyItem, 0, len(entries))
	for _, e := range entries {
		it, err := s.historyItem(r, e, now)
		if err != nil {
			s.logf("history content "+e.ID, err)
			jsonErr(w, http.StatusInternalServerError, "internal", "")
			return
		}
		items = append(items, it)
	}
	jsonOut(w, http.StatusOK, map[string]any{"items": items, "next_cursor": next})
}

func (s *Server) apiHistoryItem(w http.ResponseWriter, r *http.Request) {
	if !s.apiAuth(w, r) {
		return
	}
	e, err := s.Store.HistoryEntryByID(r.Context(), s.Owner, r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) || (err == nil && !decided(s.now())(e)) {
		jsonErr(w, http.StatusNotFound, "not_found", "")
		return
	}
	if err != nil {
		s.logf("history item", err)
		jsonErr(w, http.StatusInternalServerError, "internal", "")
		return
	}
	it, err := s.historyItem(r, e, s.now())
	if err != nil {
		s.logf("history item content", err)
		jsonErr(w, http.StatusInternalServerError, "internal", "")
		return
	}
	jsonOut(w, http.StatusOK, it)
}

// ---- bulk approval ----

// bulkProblem names one request that stops a bulk approval.
type bulkProblem struct {
	ID   string `json:"id"`
	Code string `json:"code"`
}

// bulkError rejects the whole bulk: nothing is approved and no FROM
// confirmation is recorded.
type bulkError struct {
	Status   int
	Code     string
	Message  string
	Problems []bulkProblem
}

func (e *bulkError) write(w http.ResponseWriter) {
	jsonOut(w, e.Status, map[string]any{"error": e.Code, "message": e.Message, "items": e.Problems})
}

func fail(status int, code, msg string, ps ...bulkProblem) *bulkError {
	return &bulkError{Status: status, Code: code, Message: msg, Problems: ps}
}

// bulkSet is the live state of a bulk's requests.
type bulkSet struct {
	items []store.BoundItem // sorted by id, with the live account
	reqs  map[string]store.Request
}

// bulkKind reports whether a kind may be approved in bulk: not a dashboard
// sign-in (A14), and not a batch, which has its own per-message decision.
func bulkKind(kind string) bool {
	return kind != api.KindDashboardSession && kind != api.KindEmailSendBatch
}

// liveBulk loads every named request and checks it is what the client says it
// rendered and can still be approved in bulk. It collects every offender: the
// whole bulk is refused if there is one.
func (s *Server) liveBulk(r *http.Request, in []store.BoundItem) (bulkSet, *bulkError) {
	now := s.now()
	open, err := s.Store.ListOpen(r.Context(), s.Owner)
	if err != nil {
		s.logf("bulk open", err)
		return bulkSet{}, fail(http.StatusInternalServerError, "internal", "")
	}
	kids, err := s.batchChildren(r, open, now)
	if err != nil {
		s.logf("bulk batches", err)
		return bulkSet{}, fail(http.StatusInternalServerError, "internal", "")
	}
	set := bulkSet{reqs: map[string]store.Request{}}
	var bad []bulkProblem
	for _, it := range in {
		req, err := s.Store.Fresh(r.Context(), it.ID, now)
		code := ""
		switch {
		case errors.Is(err, store.ErrNotFound):
			code = "changed"
		case err != nil:
			s.logf("bulk load", err)
			return bulkSet{}, fail(http.StatusInternalServerError, "internal", "")
		case req.Owner != s.Owner:
			code = "changed"
		case req.Status == store.StatusExpired:
			code = "expired"
		case req.Status != store.StatusPending:
			code = "not_pending"
		case !bulkKind(req.Kind):
			code = "not_bulk"
		case kids[req.ID] != "":
			code = "batch_child"
		case req.PayloadSHA256 != it.PayloadSHA256:
			code = "changed"
		case req.AccountID == "" && api.FromKinds(req.Kind):
			code = "changed"
		default:
			if ok, _ := s.Store.HasPreview(r.Context(), req.ID); !ok {
				code = "preview_unavailable"
			}
		}
		if code != "" {
			bad = append(bad, bulkProblem{it.ID, code})
			continue
		}
		set.reqs[req.ID] = req
		set.items = append(set.items, store.BoundItem{ID: req.ID, PayloadSHA256: req.PayloadSHA256, AccountID: req.AccountID})
	}
	if len(bad) > 0 {
		return bulkSet{}, fail(http.StatusConflict, bad[0].Code, bulkMessage(bad[0].Code), bad...)
	}
	sort.Slice(set.items, func(i, j int) bool { return set.items[i].ID < set.items[j].ID })
	return set, nil
}

func bulkMessage(code string) string {
	switch code {
	case "expired":
		return "A request in this selection expired. Nothing was approved."
	case "not_pending":
		return "A request in this selection was already decided. Nothing was approved."
	case "not_bulk":
		return "A request in this selection must be approved on its own page. Nothing was approved."
	case "batch_child":
		return "A message in this selection belongs to a pending batch and is decided with it. Nothing was approved."
	case "preview_unavailable":
		return "A request in this selection has no preview any more, so it cannot be approved. Nothing was approved."
	}
	return changedMsg
}

// senderAccounts is the sorted set of sending accounts of the requests that
// act from one.
func senderAccounts(set bulkSet) []string {
	seen := map[string]bool{}
	var out []string
	for _, it := range set.items {
		if api.FromKinds(set.reqs[it.ID].Kind) && !seen[it.AccountID] {
			seen[it.AccountID] = true
			out = append(out, it.AccountID)
		}
	}
	sort.Strings(out)
	return out
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	m := map[string]int{}
	for _, x := range a {
		m[x]++
	}
	for _, x := range b {
		m[x]--
	}
	for _, n := range m {
		if n != 0 {
			return false
		}
	}
	return true
}

// capWarning says an account may hit its hourly send cap before the selected
// messages are all sent. It warns; it never blocks.
type capWarning struct {
	AccountID    string `json:"account_id"`
	Address      string `json:"address"`
	Nickname     string `json:"nickname,omitempty"`
	Selected     int    `json:"selected"`
	HourlyCap    int    `json:"hourly_cap"`
	SentThisHour int    `json:"sent_this_hour"`
	OverBy       int    `json:"over_by"`
}

func (s *Server) capWarnings(r *http.Request, set bulkSet) []capWarning {
	by := map[string]*capWarning{}
	var order []string
	for _, it := range set.items {
		req := set.reqs[it.ID]
		if !api.SendKinds(req.Kind) {
			continue
		}
		pv, err := s.loadPreview(r, req)
		if err != nil || pv.HourlyCap <= 0 {
			continue
		}
		w := by[req.AccountID]
		if w == nil {
			w = &capWarning{AccountID: req.AccountID, Address: req.FromAddress, Nickname: pv.Nickname, HourlyCap: pv.HourlyCap}
			if w.Address == "" {
				w.Address = pv.FromAddress
			}
			by[req.AccountID] = w
			order = append(order, req.AccountID)
		}
		w.Selected++
		w.SentThisHour = max(w.SentThisHour, pv.SentThisHour)
	}
	out := []capWarning{}
	for _, id := range order {
		w := by[id]
		if over := w.SentThisHour + w.Selected - w.HourlyCap; over > 0 {
			w.OverBy = over
			out = append(out, *w)
		}
	}
	return out
}

// requiredAcks are the requests whose view carries a look-alike warning (A11).
// A request whose view cannot be built as pending stops the bulk.
func (s *Server) requiredAcks(r *http.Request, set bulkSet) ([]string, *bulkError) {
	var out []string
	for _, it := range set.items {
		v, err := view.Build(r.Context(), s.Store, set.reqs[it.ID], s.now())
		if err != nil {
			s.logf("bulk view "+it.ID, err)
			return nil, fail(http.StatusInternalServerError, "internal", "")
		}
		if v.State != view.StatePending {
			return nil, fail(http.StatusConflict, "preview_unavailable", bulkMessage("preview_unavailable"), bulkProblem{it.ID, "preview_unavailable"})
		}
		if v.RequiresAck {
			out = append(out, it.ID)
		}
	}
	return out, nil
}

func (s *Server) apiBulkBegin(w http.ResponseWriter, r *http.Request) {
	if !s.apiAuth(w, r) {
		return
	}
	var in struct {
		Items       []store.BoundItem `json:"items"`
		ConfirmFrom []string          `json:"confirm_from"`
		Acks        []string          `json:"acks"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxBody)).Decode(&in); err != nil {
		jsonErr(w, http.StatusBadRequest, "bad_request", "items must list each request and its payload_sha256 as rendered")
		return
	}
	switch {
	case len(in.Items) == 0:
		jsonErr(w, http.StatusBadRequest, "items_required", "items must list each request and its payload_sha256 as rendered")
		return
	case len(in.Items) > store.MaxBulk:
		jsonErr(w, http.StatusBadRequest, "too_many", fmt.Sprintf("a bulk approval holds at most %d requests", store.MaxBulk))
		return
	}
	seen := map[string]bool{}
	for _, it := range in.Items {
		if it.ID == "" || it.PayloadSHA256 == "" || seen[it.ID] {
			jsonErr(w, http.StatusBadRequest, "bad_request", "each request is listed once, with its payload_sha256")
			return
		}
		seen[it.ID] = true
	}
	set, berr := s.liveBulk(r, in.Items)
	if berr != nil {
		berr.write(w)
		return
	}
	// D7: the sender accounts shown, exactly.
	senders := senderAccounts(set)
	switch {
	case len(senders) > 0 && len(in.ConfirmFrom) == 0:
		jsonErr(w, http.StatusConflict, "from_not_confirmed", "approving needs confirm_from: every sending account that was shown")
		return
	case !sameStrings(senders, in.ConfirmFrom):
		jsonErr(w, http.StatusConflict, "from_mismatch", "the sending accounts shown are not this selection's sending accounts")
		return
	}
	// A11: an acknowledgment for each existing look-alike warning, and only those.
	required, berr := s.requiredAcks(r, set)
	if berr != nil {
		berr.write(w)
		return
	}
	for _, a := range in.Acks {
		if !contains(required, a) {
			jsonErr(w, http.StatusBadRequest, "ack_not_applicable", "an acknowledgment names a request with no look-alike warning")
			return
		}
	}
	var missing []bulkProblem
	for _, id := range required {
		if !contains(in.Acks, id) {
			missing = append(missing, bulkProblem{id, "ack_required"})
		}
	}
	if len(missing) > 0 {
		fail(http.StatusConflict, "ack_required", "Acknowledge each look-alike warning to approve.", missing...).write(w)
		return
	}
	bound := map[string]store.BoundItem{}
	for _, it := range set.items {
		bound[it.ID] = it
	}
	assertion, err := s.WebAuthn.BeginAssertion(r.Context(), s.Owner, webauthn.Binding{
		Purpose: webauthn.PurposeBulkApprove, RequestID: "bulk", PayloadSHA256: store.BulkDigest(set.items),
		Items: set.items, Acks: required,
		BulkConfirm: func(cur store.Request) (bool, error) {
			b, ok := bound[cur.ID]
			if !ok || cur.PayloadSHA256 != b.PayloadSHA256 || cur.AccountID != b.AccountID || !bulkKind(cur.Kind) {
				return false, store.ErrChanged
			}
			return api.FromKinds(cur.Kind), nil
		},
	})
	switch {
	case errors.Is(err, webauthn.ErrNoCredential):
		jsonErr(w, http.StatusConflict, "no_passkey", "no passkey is enrolled; run moose-approver enroll")
	case errors.Is(err, store.ErrChanged):
		jsonErr(w, http.StatusConflict, "changed", changedMsg)
	case errors.Is(err, store.ErrExpired):
		jsonErr(w, http.StatusConflict, "expired", bulkMessage("expired"))
	case errors.Is(err, store.ErrInvalidTransition), errors.Is(err, store.ErrNotFound):
		jsonErr(w, http.StatusConflict, "not_pending", bulkMessage("not_pending"))
	case err != nil:
		s.logf("bulk begin", err)
		jsonErr(w, http.StatusInternalServerError, "internal", "")
	default:
		jsonOut(w, http.StatusOK, map[string]any{
			"assertion": assertion, "count": len(set.items), "from_confirmed": senders, "cap_warnings": s.capWarnings(r, set),
		})
	}
}

// sameAccounts reports whether both lists, sorted by id, name the same account
// for each request.
func sameAccounts(a, b []store.BoundItem) bool {
	m := make(map[string]string, len(b))
	for _, it := range b {
		m[it.ID] = it.AccountID
	}
	for _, it := range a {
		if m[it.ID] != it.AccountID {
			return false
		}
	}
	return true
}

func contains(l []string, x string) bool {
	for _, y := range l {
		if y == x {
			return true
		}
	}
	return false
}

type bulkResult struct {
	ID              string    `json:"id"`
	Status          string    `json:"status"`
	ApprovalExpires time.Time `json:"approval_expires"`
}

func (s *Server) apiBulkFinish(w http.ResponseWriter, r *http.Request) {
	if !s.apiAuth(w, r) {
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody))
	if err != nil {
		jsonErr(w, http.StatusBadRequest, "bad_request", "")
		return
	}
	var changed *bulkError
	c, err := s.WebAuthn.FinishAssertion(r.Context(), s.Owner, body, func(c store.Challenge) error {
		if c.Purpose != webauthn.PurposeBulkApprove || c.RequestID != "bulk" || len(c.Items) == 0 || len(c.Items) > store.MaxBulk {
			return errors.New("challenge was not issued for a bulk approval")
		}
		if c.PayloadSHA256 != store.BulkDigest(c.Items) {
			return errors.New("challenge was issued for another selection")
		}
		set, berr := s.liveBulk(r, c.Items)
		if berr != nil {
			changed = berr
			return errors.New("selection changed since it was shown")
		}
		if !sameItems(c.Items, set.items) || !sameAccounts(c.Items, set.items) {
			changed = fail(http.StatusConflict, "changed", changedMsg)
			return errors.New("selection changed since it was shown")
		}
		return nil
	})
	if err != nil {
		if changed != nil {
			changed.write(w)
			return
		}
		code := http.StatusForbidden
		if !errors.Is(err, webauthn.ErrChallenge) && !errors.Is(err, webauthn.ErrBinding) && !errors.Is(err, webauthn.ErrUserVerification) && !containsRejected(err) {
			s.logf("bulk finish", err)
			code = http.StatusInternalServerError
		}
		jsonErr(w, code, "assertion_rejected", "the passkey assertion was not accepted")
		return
	}
	now := s.now()
	done, err := s.Store.ApproveMany(r.Context(), c.Items, now, func(q store.Request) bool { return api.FromKinds(q.Kind) },
		func(q store.Request) (receipt.Receipt, error) {
			return receipt.Sign(r.Context(), s.Signer, receipt.Body{
				RequestID: q.ID, Kind: q.Kind, PayloadSHA256: q.PayloadSHA256,
				ApprovedAt: now, ExpiresAt: now.Add(store.ReceiptLifetime), RPID: s.RPID,
			})
		})
	switch {
	case errors.Is(err, store.ErrChanged):
		jsonErr(w, http.StatusConflict, "changed", changedMsg)
	case errors.Is(err, store.ErrNeedsFromConfirm):
		jsonErr(w, http.StatusConflict, "from_not_confirmed", "the sending account was not confirmed")
	case errors.Is(err, store.ErrExpired):
		jsonErr(w, http.StatusConflict, "expired", bulkMessage("expired"))
	case errors.Is(err, store.ErrInvalidTransition):
		jsonErr(w, http.StatusConflict, "not_pending", bulkMessage("not_pending"))
	case err != nil:
		s.logf("bulk approve", err)
		jsonErr(w, http.StatusInternalServerError, "internal", "")
	default:
		res := make([]bulkResult, 0, len(done))
		var run []string
		for _, d := range done {
			res = append(res, bulkResult{ID: d.ID, Status: d.Status, ApprovalExpires: d.ApprovalExpires.UTC()})
			if executable(d.Kind) {
				run = append(run, d.ID)
			}
		}
		jsonOut(w, http.StatusOK, map[string]any{"approved": len(res), "results": res})
		s.notify(r.Context(), run...)
	}
}

func containsRejected(err error) bool {
	return err != nil && (errors.Is(err, webauthn.ErrCloned) || strings.Contains(err.Error(), "assertion rejected"))
}
