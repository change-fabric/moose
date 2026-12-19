// Package pages serves moose-approver's browser side: the server-rendered
// approval page for each request, the passkey enrollment page and the approval
// queue.
//
// A page shows the exact thing being approved. It renders from the ApprovalView
// (package view), the same JSON the approvals workspace reads: for mail the
// headers, recipients with soft flags, the plain-text body and the RFC822
// sha256, from the sealed preview; the account address in the FROM banner comes
// from the signed payload. Sending kinds put the banner first. The page echoes
// the payload hash it rendered, and the sending account shown, on begin;
// approving records the FROM confirmation in the same write that stores the
// challenge, and an assertion is refused unless it is recorded.
package pages

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/change-fabric/moose/internal/accounts/palette"
	"github.com/change-fabric/moose/internal/approver/api"
	"github.com/change-fabric/moose/internal/approver/receipt"
	"github.com/change-fabric/moose/internal/approver/store"
	"github.com/change-fabric/moose/internal/approver/view"
	"github.com/change-fabric/moose/internal/approver/webauthn"
	"github.com/change-fabric/moose/internal/webui"
	"github.com/change-fabric/moose/internal/workspace/session"
)

// Server serves the approval pages.
type Server struct {
	Store    *store.Store
	WebAuthn *webauthn.Service
	Signer   receipt.Signer
	RPID     string
	// Origin is the exact origin the pages are served from; it is checked on
	// every state-changing request.
	Origin string
	Owner  string
	// Guard authenticates the shared workspace session (cookie moose_ws) that
	// passkey sign-in mints and every revocation check goes through. Nil means
	// nobody is signed in: the queue shows only the sign-in.
	Guard *session.Guard
	// Bundle is the built React workspace. With it, a signed-in owner's
	// GET /approve/queue and GET /approve/queue/history are served the shell;
	// without one (and for anyone signed out) the Go pages answer.
	Bundle *webui.Bundle
	// InsecureCookies drops the Secure flag for http://localhost in dev.
	InsecureCookies bool
	// Notify is told of each approval after it is committed, so a send or an
	// enable runs without the agent's call. Nil means nobody is told; the
	// sweeper then finds the approval on its next tick.
	Notify Notifier
	Now    func() time.Time
	Log    *slog.Logger

	css   string
	shell http.Handler
}

const (
	maxBody = 1 << 16
)

// Notifier is told that requests were approved. It runs only after the
// approval is committed and its failure never reaches the owner: the approval
// stands, and the sweeper is the backstop for an event that was lost.
type Notifier interface {
	Approved(ctx context.Context, requestIDs ...string)
}

// executable reports whether an approved request of kind is carried out by
// moose-email on its own (a send, a batch or an enable).
func executable(kind string) bool {
	return kind == api.KindEmailSend || kind == api.KindEmailSendBatch || kind == api.KindAccountSendEnable
}

// notify tells Notify about ids that were just committed as approved. It never
// runs before the commit: callers invoke it after the store call returned nil.
func (s *Server) notify(ctx context.Context, ids ...string) {
	if s.Notify != nil && len(ids) > 0 {
		s.Notify.Approved(context.WithoutCancel(ctx), ids...)
	}
}

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Handler serves /approve/r/, /approve/register/ and /approve/queue.
func (s *Server) Handler() http.Handler {
	s.css = css()
	s.shell = nil
	if s.Bundle != nil {
		h, err := s.Bundle.Shell()
		if err != nil {
			s.logf("workspace shell", err)
		}
		s.shell = h
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /approve/r/{id}", s.page)
	mux.HandleFunc("GET /approve/r/{id}/state", s.state)
	mux.HandleFunc("POST /approve/r/{id}/begin", s.begin)
	mux.HandleFunc("POST /approve/r/{id}/finish", s.finish)
	mux.HandleFunc("GET /approve/register/{token}", s.registerPage)
	mux.HandleFunc("POST /approve/register/{token}/begin", s.registerBegin)
	mux.HandleFunc("POST /approve/register/{token}/finish", s.registerFinish)
	mux.HandleFunc("GET /approve/queue", s.queue)
	// The History tab is the same shell, so a hard load and a client
	// navigation agree; without a bundle it is the Go queue.
	mux.HandleFunc("GET /approve/queue/history", s.queue)
	mux.HandleFunc("POST /approve/queue/login/begin", s.queueLoginBegin)
	mux.HandleFunc("POST /approve/queue/login/finish", s.queueLoginFinish)
	mux.HandleFunc("POST /approve/queue/signout", s.queueSignOut)
	s.queueAPI(mux)
	return mux
}

// ---- plumbing ----

func (s *Server) logf(msg string, err error) {
	if s.Log != nil {
		s.Log.Error("approver pages: "+msg, "err", err)
	}
}

func nonce() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

// secureHeaders sets the page policy. img is the one picture the page may load,
// as a full URL; empty allows none.
func secureHeaders(w http.ResponseWriter, n, img string) {
	if img != "" {
		img = " img-src " + img + ";"
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "same-origin")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'nonce-"+n+"'; style-src 'nonce-"+n+"'; connect-src 'self';"+img+" base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
}

func (s *Server) writePage(w http.ResponseWriter, status int, v pageView) {
	n := nonce()
	v.Nonce, v.CSS = n, template.CSS(s.css)+rules(v)
	body, err := render(v, script)
	if err != nil {
		s.logf("render", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	img := ""
	if v.Logo != "" {
		img = s.Origin + v.Logo
	}
	secureHeaders(w, n, img)
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func jsonOut(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func jsonErr(w http.ResponseWriter, status int, code, msg string) {
	jsonOut(w, status, map[string]string{"error": code, "message": msg})
}

// sameOrigin rejects a state-changing request that did not come from this
// origin's own pages.
func (s *Server) sameOrigin(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("Origin") != s.Origin {
		jsonErr(w, http.StatusForbidden, "bad_origin", "request did not come from this site")
		return false
	}
	return true
}

func (s *Server) loadPreview(r *http.Request, req store.Request) (api.Preview, error) {
	raw, err := s.Store.Preview(r.Context(), req)
	if err != nil {
		return api.Preview{}, err
	}
	var pv api.Preview
	return pv, json.Unmarshal(raw, &pv)
}

func (s *Server) page(w http.ResponseWriter, r *http.Request) {
	req, err := s.Store.Fresh(r.Context(), r.PathValue("id"), s.now())
	if errors.Is(err, store.ErrNotFound) {
		s.writePage(w, http.StatusNotFound, approvalPage(view.NotFound()))
		return
	}
	if err != nil {
		s.logf("page", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	av, err := view.Build(r.Context(), s.Store, req, s.now())
	if err != nil {
		s.logf("view", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	v := approvalPage(av)
	if c := r.URL.Query().Get("continue"); req.Kind == api.KindDashboardSession && api.SignInContinuePaths[c] {
		v.Continue = c
	}
	if !v.Pending {
		switch {
		case av.State == view.StateApproved && v.Continue != "":
			v.Message = "This sign-in was approved. Continuing the sign-in."
		case av.State == view.StateDenied && req.Kind == api.KindDashboardSession:
			// A denied sign-in never forwards: the continue page would only
			// report the denial, and no session exists to continue into.
			v.Heading, v.Message, v.Continue = "Sign-in denied", "No session was created. Start the sign-in again from the application or the moose sign-in page.", ""
			v.Title = v.Heading
		default:
			v.Continue = ""
		}
	}
	if av.State == view.StatePreviewUnavailable || av.State == view.StateBatchUnavailable {
		v.Continue = ""
	}
	s.writePage(w, http.StatusOK, v)
}

// ---- assertion ceremony ----

type batchPlan struct {
	kept, dropped []string
	payload       []byte
	sha           string
}

// planBatch splits the batch's items by the drop list and builds the payload
// the receipt will cover. Every drop must name an item of the batch.
func planBatch(req store.Request, drops []string) (batchPlan, error) {
	parsed, err := api.ParsePayload(api.KindEmailSendBatch, req.Payload)
	if err != nil {
		return batchPlan{}, err
	}
	drop := map[string]bool{}
	for _, d := range drops {
		drop[d] = true
	}
	final := *parsed.Batch
	final.Items = nil
	var plan batchPlan
	for _, it := range parsed.Batch.Items {
		if drop[it.RequestID] {
			plan.dropped = append(plan.dropped, it.RequestID)
			delete(drop, it.RequestID)
			continue
		}
		plan.kept = append(plan.kept, it.RequestID)
		final.Items = append(final.Items, it)
	}
	if len(drop) > 0 {
		return batchPlan{}, errors.New("drop names an item that is not in the batch")
	}
	raw, err := json.Marshal(final)
	if err != nil {
		return batchPlan{}, err
	}
	canon, err := api.Canonical(raw)
	if err != nil {
		return batchPlan{}, err
	}
	plan.payload, plan.sha = canon, api.SHA256(canon)
	return plan, nil
}

// digestFor is the payload hash an assertion for this decision is bound to.
func digestFor(req store.Request, action string, drops []string) (string, error) {
	if action == webauthn.PurposeApprove && req.Kind == api.KindEmailSendBatch {
		plan, err := planBatch(req, drops)
		if err != nil {
			return "", err
		}
		if len(plan.kept) == 0 {
			return "", errors.New("a batch needs at least one message; deny it instead")
		}
		return plan.sha, nil
	}
	return req.PayloadSHA256, nil
}

// errChanged is returned from inside the write that begins an approval when
// the request is no longer what the client rendered.
var errChanged = errors.New("request changed")

const changedMsg = "This request changed. Review it again."

// liveItems is what the client must have rendered for req: the request itself
// and, for a batch, each of its messages, each with its payload hash as it is
// now. ok is false when a batch message is gone or no longer pending.
func (s *Server) liveItems(r *http.Request, req store.Request) (items []store.BoundItem, ok bool, err error) {
	items = []store.BoundItem{{ID: req.ID, PayloadSHA256: req.PayloadSHA256}}
	if req.Kind != api.KindEmailSendBatch {
		return items, true, nil
	}
	parsed, err := api.ParsePayload(req.Kind, req.Payload)
	if err != nil {
		return nil, false, err
	}
	for _, it := range parsed.Batch.Items {
		child, err := s.Store.Fresh(r.Context(), it.RequestID, s.now())
		if errors.Is(err, store.ErrNotFound) || (err == nil && child.Status != store.StatusPending) {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		items = append(items, store.BoundItem{ID: child.ID, PayloadSHA256: child.PayloadSHA256})
	}
	return items, true, nil
}

// sameItems reports whether a and b name the same requests with the same
// hashes, in any order and without repeats.
func sameItems(a, b []store.BoundItem) bool {
	if len(a) != len(b) {
		return false
	}
	want := make(map[string]string, len(b))
	for _, it := range b {
		want[it.ID] = it.PayloadSHA256
	}
	if len(want) != len(b) {
		return false
	}
	seen := make(map[string]bool, len(a))
	for _, it := range a {
		sha, ok := want[it.ID]
		if !ok || sha != it.PayloadSHA256 || sha == "" || seen[it.ID] {
			return false
		}
		seen[it.ID] = true
	}
	return true
}

// begin starts a passkey ceremony. The client says what it rendered (items,
// from the ApprovalView) and, to approve a request that acts from an account,
// which sender account it showed (confirm_from, D7). Nothing is recorded and no
// challenge is issued unless both still match the live request.
func (s *Server) begin(w http.ResponseWriter, r *http.Request) {
	if !s.sameOrigin(w, r) {
		return
	}
	var in struct {
		Action      string            `json:"action"`
		Drop        []string          `json:"drop"`
		Items       []store.BoundItem `json:"items"`
		ConfirmFrom []string          `json:"confirm_from"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxBody)).Decode(&in); err != nil || (in.Action != webauthn.PurposeApprove && in.Action != webauthn.PurposeDeny) {
		jsonErr(w, http.StatusBadRequest, "bad_request", "action must be approve or deny")
		return
	}
	if len(in.Items) == 0 {
		jsonErr(w, http.StatusBadRequest, "items_required", "items must list the request and its payload_sha256 as rendered")
		return
	}
	req, err := s.Store.Fresh(r.Context(), r.PathValue("id"), s.now())
	if errors.Is(err, store.ErrNotFound) {
		jsonErr(w, http.StatusNotFound, "not_found", "")
		return
	}
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, "internal", "")
		return
	}
	if req.Status != store.StatusPending {
		jsonErr(w, http.StatusConflict, "not_pending", "request is "+req.Status)
		return
	}
	if req.Kind == api.KindEmailSendBatch {
		if req, err = s.Store.Hydrate(r.Context(), req); err != nil {
			s.logf("hydrate batch", err)
			jsonErr(w, http.StatusInternalServerError, "internal", "")
			return
		}
	}
	live, ok, err := s.liveItems(r, req)
	if err != nil {
		s.logf("begin items", err)
		jsonErr(w, http.StatusInternalServerError, "internal", "")
		return
	}
	if !ok || !sameItems(in.Items, live) {
		jsonErr(w, http.StatusConflict, "changed", changedMsg)
		return
	}
	confirm := in.Action == webauthn.PurposeApprove && api.FromKinds(req.Kind)
	if in.Action == webauthn.PurposeApprove {
		if ok, _ := s.Store.HasPreview(r.Context(), req.ID); !ok {
			jsonErr(w, http.StatusConflict, "preview_unavailable", "the preview is gone, so this cannot be approved")
			return
		}
	}
	switch {
	case confirm && len(in.ConfirmFrom) == 0:
		jsonErr(w, http.StatusConflict, "from_not_confirmed", "approving needs confirm_from: the sending account that was shown")
		return
	case confirm && (len(in.ConfirmFrom) != 1 || in.ConfirmFrom[0] != req.AccountID || req.AccountID == ""):
		jsonErr(w, http.StatusConflict, "from_mismatch", "the sending account shown is not this request's sending account")
		return
	case !confirm && len(in.ConfirmFrom) > 0:
		jsonErr(w, http.StatusBadRequest, "from_mismatch", "this decision confirms no sending account")
		return
	}
	if in.Action == webauthn.PurposeDeny {
		in.Drop = nil
	}
	digest, err := digestFor(req, in.Action, in.Drop)
	if err != nil {
		jsonErr(w, http.StatusBadRequest, "bad_drop", err.Error())
		return
	}
	b := webauthn.Binding{Purpose: in.Action, RequestID: req.ID, PayloadSHA256: digest, Drops: in.Drop, Items: in.Items}
	if confirm {
		b.ConfirmFrom = func(cur store.Request) error {
			if cur.PayloadSHA256 != req.PayloadSHA256 || cur.AccountID != req.AccountID {
				return errChanged
			}
			return nil
		}
	}
	assertion, err := s.WebAuthn.BeginAssertion(r.Context(), req.Owner, b)
	switch {
	case errors.Is(err, webauthn.ErrNoCredential):
		jsonErr(w, http.StatusConflict, "no_passkey", "no passkey is enrolled; run moose-approver enroll")
	case errors.Is(err, errChanged):
		jsonErr(w, http.StatusConflict, "changed", changedMsg)
	case errors.Is(err, store.ErrInvalidTransition), errors.Is(err, store.ErrExpired):
		jsonErr(w, http.StatusConflict, "not_pending", err.Error())
	case err != nil:
		s.logf("begin", err)
		jsonErr(w, http.StatusInternalServerError, "internal", "")
	default:
		jsonOut(w, http.StatusOK, assertion)
	}
}

func (s *Server) finish(w http.ResponseWriter, r *http.Request) {
	if !s.sameOrigin(w, r) {
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody))
	if err != nil {
		jsonErr(w, http.StatusBadRequest, "bad_request", "")
		return
	}
	req, err := s.Store.Fresh(r.Context(), r.PathValue("id"), s.now())
	if errors.Is(err, store.ErrNotFound) {
		jsonErr(w, http.StatusNotFound, "not_found", "")
		return
	}
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, "internal", "")
		return
	}
	if req.Status != store.StatusPending {
		jsonErr(w, http.StatusConflict, "not_pending", "request is "+req.Status)
		return
	}
	if req.Kind == api.KindEmailSendBatch {
		if req, err = s.Store.Hydrate(r.Context(), req); err != nil {
			s.logf("hydrate batch", err)
			jsonErr(w, http.StatusInternalServerError, "internal", "")
			return
		}
	}
	c, err := s.WebAuthn.FinishAssertion(r.Context(), req.Owner, body, func(c store.Challenge) error {
		if c.RequestID != req.ID {
			return errors.New("challenge was issued for another request")
		}
		if c.Purpose != webauthn.PurposeApprove && c.Purpose != webauthn.PurposeDeny {
			return errors.New("challenge was issued for another purpose")
		}
		want, err := digestFor(req, c.Purpose, c.Drops)
		if err != nil {
			return err
		}
		if c.PayloadSHA256 != want {
			return errors.New("challenge was issued for another payload")
		}
		// What the client rendered, bound at begin, must still be what the
		// live rows say.
		live, ok, err := s.liveItems(r, req)
		if err != nil {
			return err
		}
		if !ok || !sameItems(c.Items, live) {
			return errors.New("request changed since it was shown")
		}
		return nil
	})
	if err != nil {
		code := http.StatusForbidden
		if !errors.Is(err, webauthn.ErrChallenge) && !errors.Is(err, webauthn.ErrBinding) && !errors.Is(err, webauthn.ErrUserVerification) && !strings.Contains(err.Error(), "assertion rejected") {
			s.logf("finish", err)
			code = http.StatusInternalServerError
		}
		jsonErr(w, code, "assertion_rejected", "the passkey assertion was not accepted")
		return
	}
	now := s.now()
	if c.Purpose == webauthn.PurposeDeny {
		if _, err := s.Store.Deny(r.Context(), req.ID, now); err != nil {
			jsonErr(w, http.StatusConflict, "not_pending", err.Error())
			return
		}
		jsonOut(w, http.StatusOK, map[string]string{"status": store.StatusDenied})
		return
	}
	sign := func(rq store.Request) (receipt.Receipt, error) {
		return receipt.Sign(r.Context(), s.Signer, receipt.Body{
			RequestID: rq.ID, Kind: rq.Kind, PayloadSHA256: rq.PayloadSHA256,
			ApprovedAt: now, ExpiresAt: now.Add(store.ReceiptLifetime), RPID: s.RPID,
		})
	}
	if req.Kind == api.KindEmailSendBatch {
		plan, err := planBatch(req, c.Drops)
		if err == nil {
			_, err = s.Store.ApproveBatch(r.Context(), req.ID, now, plan.kept, plan.dropped,
				func(store.Request) ([]byte, string, error) { return plan.payload, plan.sha, nil }, sign)
		}
		s.approved(w, err)
		if err == nil {
			s.notify(r.Context(), req.ID)
		}
		return
	}
	_, err = s.Store.Approve(r.Context(), req.ID, now, api.FromKinds(req.Kind), sign)
	s.approved(w, err)
	if err == nil && executable(req.Kind) {
		s.notify(r.Context(), req.ID)
	}
}

func (s *Server) approved(w http.ResponseWriter, err error) {
	switch {
	case err == nil:
		jsonOut(w, http.StatusOK, map[string]string{"status": store.StatusApproved})
	case errors.Is(err, store.ErrNeedsFromConfirm):
		jsonErr(w, http.StatusConflict, "from_not_confirmed", "the sending account was not confirmed")
	case errors.Is(err, store.ErrInvalidTransition), errors.Is(err, store.ErrExpired):
		jsonErr(w, http.StatusConflict, "not_pending", err.Error())
	default:
		s.logf("approve", err)
		jsonErr(w, http.StatusInternalServerError, "internal", "")
	}
}

// ---- passkey enrollment ----

func (s *Server) registerPage(w http.ResponseWriter, r *http.Request) {
	t, err := s.Store.PeekEnrollToken(r.Context(), store.Hash(r.PathValue("token")), s.now())
	if err != nil {
		s.writePage(w, http.StatusNotFound, pageView{Title: "Link not valid", Heading: "Link not valid", Body: "register-invalid"})
		return
	}
	s.writePage(w, http.StatusOK, pageView{Title: "Create passkey", Heading: "Create your passkey", Body: "register", Account: t.Owner})
}

func (s *Server) registerBegin(w http.ResponseWriter, r *http.Request) {
	if !s.sameOrigin(w, r) {
		return
	}
	creation, err := s.WebAuthn.BeginRegistration(r.Context(), r.PathValue("token"))
	if errors.Is(err, webauthn.ErrEnrollToken) {
		jsonErr(w, http.StatusForbidden, "bad_token", "this enrollment link is not valid, was used or has expired")
		return
	}
	if err != nil {
		s.logf("register begin", err)
		jsonErr(w, http.StatusInternalServerError, "internal", "")
		return
	}
	jsonOut(w, http.StatusOK, creation)
}

func (s *Server) registerFinish(w http.ResponseWriter, r *http.Request) {
	if !s.sameOrigin(w, r) {
		return
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, maxBody))
	_, err := s.WebAuthn.FinishRegistration(r.Context(), r.PathValue("token"), body)
	switch {
	case err == nil:
		jsonOut(w, http.StatusOK, map[string]bool{"ok": true})
	case errors.Is(err, webauthn.ErrEnrollToken), errors.Is(err, webauthn.ErrChallenge), errors.Is(err, webauthn.ErrBinding), errors.Is(err, webauthn.ErrUserVerification):
		jsonErr(w, http.StatusForbidden, "registration_rejected", "the passkey was not accepted")
	case strings.Contains(err.Error(), "attestation rejected") || strings.Contains(err.Error(), "malformed"):
		jsonErr(w, http.StatusBadRequest, "registration_rejected", "the passkey was not accepted")
	default:
		s.logf("register finish", err)
		jsonErr(w, http.StatusInternalServerError, "internal", "")
	}
}

// ---- queue ----

var queueLoginDigest = func() string {
	h := sha256.Sum256([]byte("moose-approver-queue-login"))
	return hex.EncodeToString(h[:])
}()

// queueAuthed reports whether r carries a live workspace session of the owner.
// Every call checks the revocation row through moose-email; a check that cannot
// be answered is not signed in. The legacy moose_approver_queue cookie is never
// read.
func (s *Server) queueAuthed(w http.ResponseWriter, r *http.Request) bool {
	if s.Guard == nil {
		return false
	}
	c, err := s.Guard.Authenticate(w, r)
	return err == nil && c.Owner == s.Owner
}

func (s *Server) queueLoginBegin(w http.ResponseWriter, r *http.Request) {
	if !s.sameOrigin(w, r) {
		return
	}
	assertion, err := s.WebAuthn.BeginAssertion(r.Context(), s.Owner, webauthn.Binding{
		Purpose: webauthn.PurposeQueueLogin, RequestID: "queue", PayloadSHA256: queueLoginDigest,
	})
	if errors.Is(err, webauthn.ErrNoCredential) {
		jsonErr(w, http.StatusConflict, "no_passkey", "no passkey is enrolled; run moose-approver enroll")
		return
	}
	if err != nil {
		s.logf("queue login begin", err)
		jsonErr(w, http.StatusInternalServerError, "internal", "")
		return
	}
	jsonOut(w, http.StatusOK, assertion)
}

func (s *Server) queueLoginFinish(w http.ResponseWriter, r *http.Request) {
	if !s.sameOrigin(w, r) {
		return
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, maxBody))
	_, err := s.WebAuthn.FinishAssertion(r.Context(), s.Owner, body, func(c store.Challenge) error {
		if c.Purpose != webauthn.PurposeQueueLogin || c.RequestID != "queue" || c.PayloadSHA256 != queueLoginDigest {
			return errors.New("challenge was not issued for the queue sign-in")
		}
		return nil
	})
	if err != nil {
		jsonErr(w, http.StatusForbidden, "assertion_rejected", "the passkey assertion was not accepted")
		return
	}
	if s.Guard == nil {
		jsonErr(w, http.StatusServiceUnavailable, "no_session_service", "workspace sessions are not configured")
		return
	}
	if _, err := s.Guard.Start(w, r, s.Owner); err != nil {
		s.logf("queue login session", err)
		jsonErr(w, http.StatusInternalServerError, "internal", "")
		return
	}
	jsonOut(w, http.StatusOK, map[string]bool{"ok": true})
}

// queueSignOut ends the workspace session. It answers ok only once the
// revocation row is written; otherwise 503 signout_not_finished, with the sid
// held in the pending-revocation cookie and retried on the next request.
func (s *Server) queueSignOut(w http.ResponseWriter, r *http.Request) {
	if !s.sameOrigin(w, r) {
		return
	}
	if s.Guard == nil {
		jsonErr(w, http.StatusServiceUnavailable, "no_session_service", "workspace sessions are not configured")
		return
	}
	if err := s.Guard.SignOut(w, r); err != nil {
		jsonErr(w, http.StatusServiceUnavailable, "signout_not_finished", "sign-out did not finish; retry")
		return
	}
	http.SetCookie(w, s.csrfCookie(-1, ""))
	w.Header().Set("Clear-Site-Data", `"cache"`)
	jsonOut(w, http.StatusOK, map[string]bool{"ok": true})
}

var kindLabels = map[string]string{
	api.KindEmailSend: "Email", api.KindAccountSendEnable: "Enable sending", api.KindEmailSendBatch: "Email batch",
	api.KindContactTrustBatch: "Trust contacts", api.KindDashboardSession: "Dashboard sign-in",
	api.KindCalendarInvite: "Calendar invitation", api.KindAccountInviteEnable: "Enable invitations",
}

// signIn is the passkey sign-in page, the one thing a signed-out visitor sees.
func (s *Server) signIn(w http.ResponseWriter, r *http.Request) {
	s.writePage(w, http.StatusUnauthorized, pageView{Title: "Sign in to moose", Heading: "Sign in to moose", Body: "login",
		SignOutPending: s.Guard.PendingSignOut(r)})
}

// queue lists pending approvals grouped by account (R8). It needs a passkey
// sign-in first, because the list links to every pending approval.
// /approve/queue?select=a,b (a bundle link) serves the same page: the
// workspace passes select to the queue API, which answers per id and approves
// nothing.
func (s *Server) queue(w http.ResponseWriter, r *http.Request) {
	if !s.queueAuthed(w, r) {
		s.signIn(w, r)
		return
	}
	if s.shell != nil {
		s.shell.ServeHTTP(w, r)
		return
	}
	open, err := s.Store.ListOpen(r.Context(), s.Owner)
	if err != nil {
		s.logf("queue", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	now := s.now()
	groups := map[string]*queueGroup{}
	var order []string
	for _, req := range open {
		if req.Status != store.StatusPending || !now.Before(req.Expires) || req.Kind == api.KindDashboardSession {
			continue
		}
		key := req.AccountID
		g := groups[key]
		if g == nil {
			g = &queueGroup{N: len(order), Title: "Not tied to an account"}
			if key != "" {
				g.HasAccount, g.Title = true, key
				if pv, err := s.loadPreview(r, req); err == nil {
					g.Title, g.Address = pv.Nickname, req.FromAddress
					if g.Address == "" {
						g.Address = pv.FromAddress
					}
					look := palette.Resolve(pv.Color, pv.Pattern, pv.ColorIndex)
					g.Class, g.Rule, g.ColorName = fmt.Sprintf("ag%d", g.N), accountRule(fmt.Sprintf("ag%d", g.N), look.Hex, view.TokensOf(look)), look.Name
					g.PatternClass = "pat-" + look.Pattern
				}
			}
			groups[key] = g
			order = append(order, key)
		}
		detail := ""
		hreq, _ := s.Store.Hydrate(r.Context(), req)
		if p, err := api.ParsePayload(req.Kind, hreq.Payload); err == nil {
			switch {
			case p.Email != nil:
				detail = count(len(p.Email.Recipients), "recipient")
			case p.Batch != nil:
				detail = count(len(p.Batch.Items), "message")
			case p.Trust != nil:
				detail = count(len(p.Trust.Changes), "address")
			case p.Dashboard != nil:
				detail = p.Dashboard.ClientName
			case p.Invite != nil:
				detail = fmt.Sprintf("%s, %d to be emailed", p.Invite.Operation, len(p.Invite.Recipients))
			}
		}
		g.Rows = append(g.Rows, queueRow{
			Label: kindLabels[req.Kind], Detail: detail, URL: "/approve/r/" + req.ID, Age: view.Since(now, req.Created) + " old",
		})
	}
	sort.SliceStable(order, func(i, j int) bool { return (order[i] == "") != (order[j] == "") && order[j] == "" })
	v := pageView{Title: "Approval queue", Heading: "Approval queue", Body: "queue"}
	for n, k := range order {
		groups[k].N = n
		v.Groups = append(v.Groups, *groups[k])
	}
	s.writePage(w, http.StatusOK, v)
}

// rules is the per-account CSS for the banner and queue swatches on a page.
func rules(v pageView) template.CSS {
	var b strings.Builder
	if v.Pending && v.V.From != nil {
		b.WriteString(string(accountRule("ab", v.V.From.Color, v.V.From.Tokens)))
	}
	for _, g := range v.Groups {
		b.WriteString(string(g.Rule))
	}
	return template.CSS(b.String())
}
