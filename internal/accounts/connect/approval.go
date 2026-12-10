package connect

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/change-fabric/moose/internal/accounts/store"
)

// sendEnableWindow is how long one account-send-enable request is reused for
// the same account: it matches the approver's 15 minute request lifetime, so a
// double click shares one request and a retry after expiry gets a fresh one.
const sendEnableWindow = 15 * time.Minute

// SendEnablePayload returns the canonical JSON of an account-send-enable
// payload, {account_id, from_address, owner}: keys sorted, no HTML escaping.
// The receipt's payload_sha256 covers it, so the approval is bound to this
// account and exact from address.
func SendEnablePayload(owner string, a store.Account) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	// A map marshals with sorted keys.
	_ = enc.Encode(map[string]string{"owner": owner, "account_id": a.ID, "from_address": a.Address})
	return bytes.TrimRight(buf.Bytes(), "\n")
}

// RequestSendEnable asks the approver for an `account-send-enable` approval for
// a and records the request locally. The connect page's Enable send button and
// the email_account_enable_send tool share it, so both create the same request.
// Repeating the call within sendEnableWindow returns the same request.
func RequestSendEnable(ctx context.Context, st store.Store, ap Approver, a store.Account, now time.Time) (ApprovalResponse, error) {
	payload := SendEnablePayload(a.Owner, a)
	sum := sha256.Sum256(payload)
	wantSHA := hex.EncodeToString(sum[:])
	window := now.Unix() / int64(sendEnableWindow/time.Second)
	keyHash := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%s|%s|%d", store.KindAccountSendEnable, a.Owner, a.ID, a.Address, window)))
	key := hex.EncodeToString(keyHash[:])

	resp, err := ap.CreateRequest(ctx, ApprovalRequest{
		IdempotencyKey: key,
		Kind:           store.KindAccountSendEnable,
		Payload:        payload,
		Preview:        sendEnablePreview(ctx, st, a),
	})
	if err != nil {
		return ApprovalResponse{}, err
	}
	if resp.PayloadSHA256 != wantSHA {
		return ApprovalResponse{}, fmt.Errorf("approver hashed a different payload (%s, want %s)", resp.PayloadSHA256, wantSHA)
	}
	_, _, err = st.CreateApproval(ctx, store.Approval{
		ID: resp.RequestID, Owner: a.Owner, Kind: store.KindAccountSendEnable, AccountID: a.ID,
		IdempotencyKey: key, PayloadSHA256: wantSHA, Payload: payload, ApprovalURL: resp.ApprovalURL,
		Status: store.ApprovalPending, Created: now, Expires: resp.ExpiresAt,
	}, now)
	if err != nil && !isDuplicate(err) {
		return ApprovalResponse{}, err
	}
	return resp, nil
}

// sendEnablePreview is the banner the approver shows for the request. The
// siblings let it warn about look-alike accounts; they travel as JSON because
// the preview is a flat string map.
func sendEnablePreview(ctx context.Context, st store.Store, a store.Account) map[string]string {
	nick := a.Nickname
	if nick == "" {
		nick = a.Address
	}
	pv := map[string]string{
		"action": "Enable sending", "nickname": nick, "from_address": a.Address, "account_id": a.ID,
		"display_name": a.DisplayName, "color_index": strconv.Itoa(a.ColorIndex), "color": a.Color, "pattern": a.Pattern, "account_status": a.Status,
	}
	type sibling struct {
		AccountID   string `json:"account_id"`
		Nickname    string `json:"nickname"`
		Address     string `json:"address"`
		DisplayName string `json:"display_name,omitempty"`
	}
	var sibs []sibling
	if accts, err := st.ListAccounts(ctx, a.Owner); err == nil {
		for _, o := range accts {
			if o.ID == a.ID {
				continue
			}
			n := o.Nickname
			if n == "" {
				n = o.Address
			}
			sibs = append(sibs, sibling{o.ID, n, o.Address, o.DisplayName})
		}
	}
	if len(sibs) > 0 {
		if b, err := json.Marshal(sibs); err == nil {
			pv["siblings"] = string(b)
		}
	}
	return pv
}

// isDuplicate reports a request id the store already holds, which happens when
// the approver returned an existing request for a repeated idempotency key.
func isDuplicate(err error) bool { return errors.Is(err, store.ErrConflict) }

// applyEnables applies any approved Enable sending request before the accounts
// render. Only an account with sending off and a pending or approved request in
// the store costs an approver call. An error leaves the row as it was.
func (s *Server) applyEnables(ctx context.Context, accts []store.Account) {
	if s.d.Enables == nil {
		return
	}
	for i, a := range accts {
		if a.SendEnabled {
			continue
		}
		open, err := hasOpenEnable(ctx, s.d.Store, a)
		if err != nil {
			s.d.Log.Warn("connect: find send enable requests", "account", a.ID, "err", err.Error())
			continue
		}
		if !open {
			continue
		}
		got, _, err := s.d.Enables.ApplyEnable(ctx, a)
		if err != nil {
			s.d.Log.Warn("connect: apply send enable", "account", a.ID, "err", err.Error())
			continue
		}
		accts[i] = got
	}
}

func hasOpenEnable(ctx context.Context, st store.Store, a store.Account) (bool, error) {
	aps, err := st.FindApprovals(ctx, store.KindAccountSendEnable, a.ID)
	if err != nil {
		return false, err
	}
	for _, ap := range aps {
		if ap.Owner == a.Owner && (ap.Status == store.ApprovalPending || ap.Status == store.ApprovalApproved) {
			return true, nil
		}
	}
	return false, nil
}
