package connect

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"golang.org/x/oauth2"

	"github.com/change-fabric/moose/internal/accounts/store"
)

// opErr is a refused or failed account action. The form handlers render it as
// an error page and the JSON API as {error:{code,message}}; both come from the
// same checks, so the two surfaces cannot disagree about what is allowed.
type opErr struct {
	status int
	code   string
	title  string
	msg    string
	// cause is logged, never sent to the browser.
	cause string
}

func (e *opErr) Error() string { return e.code + ": " + e.msg }

func internalErr(what string, err error) *opErr {
	return &opErr{status: 500, code: "internal", title: "Something went wrong",
		msg: "The request could not be completed. Nothing was changed that you need to undo; try again.", cause: what + ": " + err.Error()}
}

func (s *Server) lookupAccount(ctx context.Context, owner, id string) (store.Account, *opErr) {
	a, err := s.d.Store.GetAccount(ctx, owner, id)
	if errors.Is(err, store.ErrNotFound) {
		return store.Account{}, &opErr{status: 404, code: "not_found", title: "Account not found", msg: "That account is not connected here."}
	}
	if err != nil {
		return store.Account{}, internalErr("get account", err)
	}
	return a, nil
}

// disableSendOp turns send off and cancels any open Enable sending request, so
// the next page load cannot apply an old approval and turn it back on. Already
// off is not an error; the cancel still runs.
func (s *Server) disableSendOp(ctx context.Context, owner string, a store.Account) *opErr {
	if a.SendEnabled {
		if err := s.d.Store.UpdateAccount(ctx, owner, a.ID, store.AccountPatch{SendEnabled: store.Ptr(false)}); err != nil {
			return internalErr("disable send", err)
		}
	}
	if s.d.Enables != nil {
		if err := s.d.Enables.Disable(ctx, a); err != nil {
			return internalErr("cancel send enable requests", err)
		}
	}
	return nil
}

// disconnectOp deletes the account's tokens once confirm is its address, then
// withdraws the grant at Google. kept reports that Google may still hold it; the
// account is disconnected here either way.
func (s *Server) disconnectOp(ctx context.Context, owner string, a store.Account, confirm string) (kept bool, oe *opErr) {
	if !strings.EqualFold(strings.TrimSpace(confirm), a.Address) {
		return false, &opErr{status: 400, code: "confirm_mismatch", title: "Address did not match",
			msg: fmt.Sprintf("To disconnect %s, type its address exactly. Nothing was changed.", a.Address)}
	}
	if err := s.d.Store.DisconnectAccount(ctx, owner, a.ID, s.d.Now()); err != nil {
		return false, internalErr("disconnect", err)
	}
	return s.revokeGrant(ctx, a), nil
}

// enableSendOp asks the approver for a send-enable approval and returns the
// approval URL. An empty URL with no error means send was already on.
func (s *Server) enableSendOp(ctx context.Context, a store.Account) (string, *opErr) {
	switch {
	case a.SendEnabled:
		return "", nil
	case a.Status != store.StatusOK:
		return "", &opErr{status: 409, code: "account_not_ready", title: "Account not ready",
			msg: fmt.Sprintf("%s is %s. Reconnect it before enabling send.", a.Address, strings.ReplaceAll(a.Status, "_", " "))}
	case s.d.Approver == nil:
		return "", &opErr{status: 503, code: "approver_unavailable", title: "Approver not configured",
			msg: "Enabling send needs a passkey approval and this deployment has no approver configured."}
	}
	resp, err := RequestSendEnable(ctx, s.d.Store, s.d.Approver, a, s.d.Now())
	if err != nil {
		s.d.Log.Warn("connect: enable-send request failed", "account_id", a.ID, "err", err.Error())
		return "", &opErr{status: 502, code: "approval_failed", title: "Approval not created", msg: "The approver could not create the request. Try again in a moment."}
	}
	dest, err := url.Parse(resp.ApprovalURL)
	if err != nil || dest.Host != s.baseURL.Host || (dest.Scheme != "https" && dest.Scheme != s.baseURL.Scheme) {
		s.d.Log.Warn("connect: approver returned a foreign approval url", "account_id", a.ID)
		return "", &opErr{status: 502, code: "approval_failed", title: "Approval not created", msg: "The approver returned an unexpected address."}
	}
	return resp.ApprovalURL, nil
}

// grantCalendarOp stores a connect attempt for an incremental calendar consent
// and returns the provider URL to send the browser to.
func (s *Server) grantCalendarOp(ctx context.Context, owner string, a store.Account) (string, *opErr) {
	if !s.d.CalendarEnabled {
		return "", &opErr{status: 404, code: "calendar_unavailable", title: "Calendar not available", msg: "Calendar is not turned on for this moose."}
	}
	ad, err := s.adapters.Get(accountProvider(a))
	if err != nil {
		return "", &opErr{status: 404, code: "provider_unavailable", title: "Provider not available", msg: "That account's provider is not available on this moose."}
	}
	if a.Status != store.StatusOK {
		return "", &opErr{status: 409, code: "account_not_ready", title: "Account not ready",
			msg: fmt.Sprintf("%s is %s. Reconnect it before granting calendar access.", a.Address, strings.ReplaceAll(a.Status, "_", " "))}
	}
	cfg, err := ad.GrantConfig(store.ServiceCalendar, a)
	if err != nil {
		return "", &opErr{status: 409, code: "calendar_unsupported", title: "Calendar not supported", msg: ad.Label() + " accounts cannot be granted calendar access here."}
	}
	state := randomToken(32)
	verifier := oauth2.GenerateVerifier()
	if err := s.d.Store.PutConnectState(ctx, store.ConnectState{
		Hash: store.HashSecret(state), Owner: owner, Verifier: verifier, Provider: ad.Name(),
		GrantAccountID: a.ID, Service: store.ServiceCalendar, Expires: s.d.Now().Add(store.ConnectStateTTL),
	}); err != nil {
		return "", internalErr("store connect state", err)
	}
	opts := append([]oauth2.AuthCodeOption{oauth2.S256ChallengeOption(verifier)}, ad.GrantOptions(a.Address)...)
	return cfg.AuthCodeURL(state, opts...), nil
}
