package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/change-fabric/moose/internal/accounts/fanout"
	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/audit"
	"github.com/change-fabric/moose/internal/email/sendflow"
	"github.com/change-fabric/moose/internal/mcpkit"
)

// sendError maps an engine refusal to a tool error.
func sendError(ctx context.Context, err error) *sdk.CallToolResult {
	var e *sendflow.Error
	if errors.As(err, &e) {
		return mcpkit.ErrorResult(ctx, e.Code, e.Msg)
	}
	return mcpkit.ErrorResult(ctx, "internal", "the send request failed")
}

// refuseReadOnly refuses a send request or an enable on an account whose
// provider is read-only, so no approval is asked for something that cannot happen.
func (d Deps) refuseReadOnly(ctx context.Context, a store.Account) *sdk.CallToolResult {
	if d.Providers == nil {
		return nil
	}
	p, err := d.provider(ctx, a)
	if err != nil {
		return d.providerError(ctx, a, err)
	}
	return readOnlyRefusal(ctx, p, a)
}

func (d Deps) needSend(ctx context.Context) *sdk.CallToolResult {
	if d.Send == nil {
		return mcpkit.ErrorResult(ctx, "internal", "sending is not configured on this server")
	}
	return nil
}

// ---- email_request_send ----

// RequestSendIn is the email_request_send input: one draft, or a batch of
// drafts from the same account.
type RequestSendIn struct {
	AccountID   string   `json:"account_id"`
	FromAddress string   `json:"from_address"`
	DraftID     string   `json:"draft_id,omitempty"`
	Drafts      []string `json:"drafts,omitempty"`
	// Message is the draft-less request, for accounts whose provider keeps no
	// drafts (Proton Mail). moose builds the message from it.
	Message *sendflow.Compose `json:"message,omitempty"`
	// Messages is up to 25 draft-less messages, each its own request.
	Messages []sendflow.Compose `json:"messages,omitempty"`
	// BundleWith holds request ids from earlier calls (any account or
	// provider) to put on one approval link with the ones this call creates.
	BundleWith []string `json:"bundle_with,omitempty"`
}

// RequestSendOut is the email_request_send output.
type RequestSendOut struct {
	// Status is pending: the owner has to approve with a passkey. Open
	// ApprovalURL on a phone, then call email_send_status with RequestID.
	Status      string `json:"status"`
	RequestID   string `json:"request_id"`
	ApprovalURL string `json:"approval_url,omitempty"`
	// EnableApprovalURL is set with status needs_enable: the account has send
	// off, so no send request exists yet. The owner approves the enable here,
	// then the agent calls email_request_send again.
	EnableApprovalURL string `json:"enable_approval_url,omitempty"`
	EnableRequestID   string `json:"enable_request_id,omitempty"`
	// WatchURL reports only the approval state; poll it every 5 seconds. With
	// needs_enable it watches the enable approval.
	WatchURL string          `json:"watch_url,omitempty"`
	Batch    bool            `json:"batch"`
	Account  AccountRef      `json:"account"`
	Items    []sendflow.Item `json:"items"`
	// Requests is set for `messages`: one entry per message, in order, each
	// created (with its request_id and approval_url) or failed (with a code).
	Requests []sendflow.MessageResult `json:"requests,omitempty"`
	Note     string                   `json:"note"`
	// BundleURL opens the owner's queue with every id in Bundle pre-selected
	// for one passkey tap. It only selects; the tap signs the items left
	// selected. Set only when every id is selected.
	BundleURL string                `json:"bundle_url,omitempty"`
	Bundle    []sendflow.BundleEntry `json:"bundle,omitempty"`
}

func (d Deps) registerRequestSend(s *sdk.Server) {
	str := func(desc string) *jsonschema.Schema { return &jsonschema.Schema{Type: "string", Description: desc} }
	mcpkit.AddTool(s, &sdk.Tool{
		Name: ToolRequestSend,
		Description: "Ask the owner to approve sending a draft. moose snapshots the draft's exact bytes (plain text, or HTML with its text alternative; no attachments; at most 256 KB), shows them on the owner's phone " +
			"and waits for a passkey approval; you get status pending and an approval_url to hand to the owner. The send is refused unless sending is enabled for the " +
			"account: if it is off you get status needs_enable and an enable_approval_url (no send request exists yet); once the owner approves that, call this tool again. Pass one draft_id, or `drafts` to send several from the same account with one approval. " +
			"Accounts whose provider keeps no drafts (Proton Mail; email_create_draft answers unsupported_for_provider) take `message` instead: {to, cc, bcc, subject, body, html}; plain text, or html with body as its required text alternative under the same strict allow-list as email_create_draft; From is the account. moose builds the bytes once and the owner approves exactly those; other providers refuse `message`. " +
			"`messages` (up to 25 of the same objects) makes one independent request per message, each with its own approval_url: best effort and idempotent, every message comes back created or failed, and calling again with the same list creates only the missing ones. " +
			"After the owner approves, call email_send_status to carry it out. " + WriteGuidance,
		InputSchema: &jsonschema.Schema{
			Type:     "object",
			Properties: map[string]*jsonschema.Schema{
				"bundle_with": {Type: "array", Items: &jsonschema.Schema{Type: "string"},
					Description: "Request ids from earlier calls (any account, Gmail or Proton) to put on ONE approval link with the requests this call creates; the output's bundle_url opens the owner's queue with them all pre-selected, and bundle lists each id as selected, unknown, not_pending or foreign. Every id must exist, be pending and be the owner's, at most 25 in all, else bundle_invalid and no link. Alone (no draft or message), it only builds the link and account_id and from_address are not needed. The link approves nothing: the owner's passkey tap does."},
				"account_id":   str("The sending account: its id or exact address. Required unless only bundle_with is given."),
				"from_address": str("The account's exact address, restated. Required unless only bundle_with is given."),
				"draft_id":     str("Composite draft id (acc_...:draft) from email_create_draft."),
				"drafts":       strList("Several composite draft ids, all from this one account, approved together."),
				"messages": {Type: "array", MaxItems: jsonschema.Ptr(25), Description: "Up to 25 draft-less messages (Proton Mail), each the same object as message and each its own independent send request with its own approval_url. Best effort and idempotent: the response lists every message as created or failed; call again with the same list to create only the missing ones. Not with message, draft_id or drafts.",
					Items: &jsonschema.Schema{Type: "object", Properties: map[string]*jsonschema.Schema{
						"to":      strList("Recipient addresses."),
						"cc":      strList("Cc addresses."),
						"bcc":     strList("Bcc addresses."),
						"subject": str("Subject line."),
						"body":    str("Plain-text body. Required when html is set: it is the text alternative."),
						"html":    str(htmlHelp),
					}}},
				"message": {Type: "object", Description: "Draft-less send, only for providers that keep no drafts (Proton Mail). Not with draft_id or drafts.",
					Properties: map[string]*jsonschema.Schema{
						"to":      strList("Recipient addresses."),
						"cc":      strList("Cc addresses."),
						"bcc":     strList("Bcc addresses."),
						"subject": str("Subject line."),
						"body":    str("Plain-text body. Required when html is set: it is the text alternative."),
						"html":    str(htmlHelp),
					}},
			},
		},
	}, mcpkit.Write(), d.requestSend)
}

func (d Deps) requestSend(ctx context.Context, req *sdk.CallToolRequest, in RequestSendIn) (*sdk.CallToolResult, RequestSendOut, error) {
	audit.FromContext(ctx).SetAction(ToolRequestSend, "", "")
	owner := d.owner(req)
	if owner == "" {
		return mcpkit.ErrorResult(ctx, "unauthorized", "no signed-in owner for this request"), RequestSendOut{}, nil
	}
	if bad := d.needSend(ctx); bad != nil {
		return bad, RequestSendOut{}, nil
	}
	if len(in.BundleWith) > 0 {
		creating := in.Message != nil || in.Messages != nil || in.DraftID != "" || len(in.Drafts) > 0
		if !creating {
			return d.bundleOnly(ctx, owner, in.BundleWith)
		}
		if len(in.Drafts) > 1 {
			// A draft batch is one email-send-batch request; the bundle
			// review and the bulk API both exclude batches, so it could not
			// be approved from the link. Refuse before creating anything.
			return mcpkit.ErrorResult(ctx, "bundle_invalid",
				"bundle_with cannot include a drafts batch: the bundle link does not approve batches. Send the drafts without bundle_with, or one draft_id per call, or use messages."), RequestSendOut{}, nil
		}
		fresh := 1
		if in.Messages != nil {
			fresh = len(in.Messages)
		}
		if bad := d.checkBundle(ctx, owner, in.BundleWith, fresh); bad != nil {
			return bad, RequestSendOut{}, nil
		}
	}
	ids := in.Drafts
	switch {
	case in.Messages != nil && (in.Message != nil || in.DraftID != "" || len(in.Drafts) > 0):
		return mcpkit.ErrorResult(ctx, "invalid_input", "pass messages, message or draft ids, not a mix"), RequestSendOut{}, nil
	case in.Messages != nil && len(in.Messages) == 0:
		return mcpkit.ErrorResult(ctx, "invalid_input", "messages is empty: list at least one message"), RequestSendOut{}, nil
	case in.Messages != nil:
	case in.Message != nil && (in.DraftID != "" || len(in.Drafts) > 0):
		return mcpkit.ErrorResult(ctx, "invalid_input", "pass message or draft ids, not both"), RequestSendOut{}, nil
	case in.Message != nil:
	case in.DraftID != "" && len(in.Drafts) > 0:
		return mcpkit.ErrorResult(ctx, "invalid_input", "pass draft_id or drafts, not both"), RequestSendOut{}, nil
	case in.DraftID != "":
		ids = []string{in.DraftID}
	case len(ids) == 0:
		return mcpkit.ErrorResult(ctx, "invalid_input", "name the draft to send: draft_id, or drafts for a batch"), RequestSendOut{}, nil
	}
	a, bad := d.writeAccount(ctx, owner, in.AccountID, in.FromAddress)
	if bad != nil {
		return bad, RequestSendOut{}, nil
	}
	raw := make([]string, 0, len(ids))
	for _, id := range ids {
		accID, rawID, ok := splitID(id)
		switch {
		case !ok:
			return mcpkit.ErrorResult(ctx, "invalid_input", fmt.Sprintf("draft id %q must be a composite id like acc_xxxx:draft_id, as returned by email_create_draft", clip(id, 60))), RequestSendOut{}, nil
		case accID != a.ID:
			return mcpkit.ErrorResult(ctx, "cross_account_batch",
				fmt.Sprintf("draft %s belongs to another account than %s; a request holds drafts from one account only", id, a.Address)), RequestSendOut{}, nil
		}
		raw = append(raw, rawID)
	}
	if bad := d.refuseReadOnly(ctx, a); bad != nil {
		return bad, RequestSendOut{}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	if a.Status == store.StatusOK && !a.SendEnabled {
		// An enable approved since the last call is applied first. Otherwise
		// the request is not created: the approver refuses a send while send
		// is off (R11), so the agent gets the enable link and asks again.
		fresh, applied, err := d.Send.ApplyEnable(ctx, a)
		if err != nil {
			return sendError(ctx, err), RequestSendOut{}, nil
		}
		if applied {
			a = fresh
		} else {
			res, err := d.Send.RequestEnable(ctx, a, in.FromAddress)
			if err != nil {
				return sendError(ctx, err), RequestSendOut{}, nil
			}
			return nil, RequestSendOut{Status: "needs_enable", EnableApprovalURL: res.ApprovalURL, EnableRequestID: res.RequestID,
				WatchURL: mcpkit.WatchURL(res.ApprovalURL), Account: refOf(a),
				Note: "Sending is off for " + a.Address + ", so no send request was made. Give enable_approval_url to the owner to approve with their passkey. " +
					"After they approve it, call email_request_send again with the same draft; that call returns the approval_url for the send itself." +
					mcpkit.WatchNote("email_request_send")}, nil
		}
	}
	if in.Message != nil || in.Messages != nil {
		raw = nil
	}
	out, err := d.Send.RequestSend(ctx, sendflow.RequestIn{Account: a, FromAddress: in.FromAddress, DraftIDs: raw, Message: in.Message, Messages: in.Messages})
	if err != nil {
		return sendError(ctx, err), RequestSendOut{}, nil
	}
	for i := range out.Items {
		if out.Items[i].DraftID != "" {
			out.Items[i].DraftID = compositeID(a.ID, out.Items[i].DraftID)
		}
	}
	note := "Give the approval_url to the owner to open on their phone; they approve with their passkey. Then call email_send_status with this request_id." +
		mcpkit.WatchNote("email_send_status")
	if out.Status != "pending" {
		note = "These exact bytes were requested before; call email_send_status with the request_id for where it stands."
	}
	if in.Messages != nil {
		note = "Each message is its own request: hand each created entry's approval_url to the owner and call email_send_status per request_id. " +
			"A failed entry made no request; call again with the same messages to create only the missing ones (nothing is duplicated)." +
			mcpkit.WatchNote("email_send_status")
		res := RequestSendOut{Status: out.Status, Account: refOf(a), Items: out.Items, Requests: out.Results, Note: note}
		d.addBundle(ctx, owner, in.BundleWith, &res)
		return nil, res, nil
	}
	if len(out.Items) == 1 && out.Items[0].Note != "" {
		note = out.Items[0].Note
	}
	res := RequestSendOut{Status: out.Status, RequestID: out.RequestID, ApprovalURL: out.ApprovalURL, WatchURL: mcpkit.WatchURL(out.ApprovalURL), Batch: out.Batch,
		Account: refOf(a), Items: out.Items, Note: note}
	d.addBundle(ctx, owner, in.BundleWith, &res)
	return nil, res, nil
}

// maxBundle is how many requests one bundle link may select (the bulk cap).
const maxBundle = 25

// checkBundle refuses bundle_with before anything is created: every id must
// exist, be pending and be the owner's, and with fresh new requests the total
// must stay within the bulk cap. It names every bad id.
func (d Deps) checkBundle(ctx context.Context, owner string, with []string, fresh int) *sdk.CallToolResult {
	b := d.Send.Bundle(ctx, owner, with)
	if len(b.Bad) > 0 {
		parts := make([]string, 0, len(b.Bad))
		for _, e := range b.Entries {
			if e.Selection != sendflow.SelectionSelected {
				parts = append(parts, e.RequestID+" ("+e.Selection+")")
			}
		}
		return mcpkit.ErrorResult(ctx, "bundle_invalid", "no link was built; these ids cannot be bundled: "+strings.Join(parts, ", "))
	}
	if len(b.Entries)+fresh > maxBundle {
		return mcpkit.ErrorResult(ctx, "bundle_invalid", fmt.Sprintf("no link was built; a bundle holds at most %d requests, this one would hold %d", maxBundle, len(b.Entries)+fresh))
	}
	return nil
}

// bundleOnly builds the link for ids from earlier calls and creates nothing.
func (d Deps) bundleOnly(ctx context.Context, owner string, with []string) (*sdk.CallToolResult, RequestSendOut, error) {
	if bad := d.checkBundle(ctx, owner, with, 0); bad != nil {
		return bad, RequestSendOut{}, nil
	}
	res := RequestSendOut{Status: "bundle"}
	d.addBundle(ctx, owner, with, &res)
	return nil, res, nil
}

// addBundle puts the link and the per-id status on res: the requests this call
// created plus bundle_with. A bad id leaves no link.
func (d Deps) addBundle(ctx context.Context, owner string, with []string, res *RequestSendOut) {
	if len(with) == 0 {
		return
	}
	var ids []string
	if res.Batch {
		ids = append(ids, res.RequestID)
	} else {
		for _, it := range res.Items {
			if it.RequestID != "" {
				ids = append(ids, it.RequestID)
			}
		}
	}
	ids = append(ids, with...)
	b := d.Send.Bundle(ctx, owner, ids)
	res.Bundle, res.BundleURL = b.Entries, b.URL
	if b.URL != "" {
		res.Note += " bundle_url opens the owner's queue with all " + fmt.Sprint(len(b.Entries)) + " requests selected; the owner still taps their passkey once to approve."
	} else {
		res.Note += " No bundle_url: not every id could be selected; see bundle."
	}
}

// ---- email_send_status ----

// SendStatusIn is the email_send_status input.
type SendStatusIn struct {
	RequestID string `json:"request_id"`
}

func (d Deps) registerSendStatus(s *sdk.Server) {
	mcpkit.AddTool(s, &sdk.Tool{
		Name: ToolSendStatus,
		Description: "Check a send request and, once the owner has approved it, carry it out. Call it again until it reaches a final state: " +
			"sent, failed, unknown (it is not known whether the message left; check the Sent folder, it is never retried; on Microsoft moose keeps looking for the sent copy), sent_mismatch, would_send (approved, but live sending is switched off), " +
			"denied or expired. pending means the approval is still waiting, or the send is approved but the account's enable is not yet (the owner approves the enable, then call again); blocked, rate_limited and already_claimed explain why nothing was sent yet. " +
			"The message sent is the snapshot the owner approved, never the draft as it is now, and it is sent at most once; on Gmail the bytes are identical, on Microsoft the sender, recipients, subject and text are checked against the approval after sending. " +
			"sent means the provider accepted the message; delivery is not confirmed, and a bounce can still arrive later. submitted (Microsoft) means the provider accepted the send but the sent copy is not confirmed yet: call again. sent_mismatch means the sent copy differs from the approval; it is never retried and sending for that provider is switched off. " +
			"After a send the source draft is deleted, unless it was edited after approval; then it is kept and source_draft_retained names it. Pass a batch's request_id to carry out every message in it. " + WriteGuidance,
		InputSchema: &jsonschema.Schema{
			Type:     "object",
			Required: []string{"request_id"},
			Properties: map[string]*jsonschema.Schema{
				"request_id": {Type: "string", Description: "The request_id from email_request_send."},
			},
		},
	}, mcpkit.Write(), d.sendStatus)
}

func (d Deps) sendStatus(ctx context.Context, req *sdk.CallToolRequest, in SendStatusIn) (*sdk.CallToolResult, sendflow.StatusOut, error) {
	audit.FromContext(ctx).SetAction(ToolSendStatus, "", "")
	owner := d.owner(req)
	if owner == "" {
		return mcpkit.ErrorResult(ctx, "unauthorized", "no signed-in owner for this request"), sendflow.StatusOut{}, nil
	}
	if bad := d.needSend(ctx); bad != nil {
		return bad, sendflow.StatusOut{}, nil
	}
	if strings.TrimSpace(in.RequestID) == "" {
		return mcpkit.ErrorResult(ctx, "invalid_input", "request_id is required"), sendflow.StatusOut{}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 28*time.Second)
	defer cancel()
	out, err := d.Send.Status(ctx, owner, strings.TrimSpace(in.RequestID))
	if err != nil {
		return sendError(ctx, err), sendflow.StatusOut{}, nil
	}
	if out.SourceDraftID != "" {
		out.SourceDraftID = compositeID(out.AccountID, out.SourceDraftID)
	}
	for i := range out.Items {
		if out.Items[i].SourceDraftID != "" {
			out.Items[i].SourceDraftID = compositeID(out.Items[i].AccountID, out.Items[i].SourceDraftID)
		}
	}
	return nil, out, nil
}

// ---- email_account_enable_send ----

// EnableSendIn is the email_account_enable_send input.
type EnableSendIn struct {
	AccountID   string `json:"account_id"`
	FromAddress string `json:"from_address"`
	Enable      bool   `json:"enable"`
}

// EnableSendOut is the email_account_enable_send output.
type EnableSendOut struct {
	// Status is pending (waiting for the passkey approval), enabled,
	// already_enabled or disabled.
	Status      string     `json:"status"`
	Account     AccountRef `json:"account"`
	SendEnabled bool       `json:"send_enabled"`
	RequestID   string     `json:"request_id,omitempty"`
	ApprovalURL string     `json:"approval_url,omitempty"`
	WatchURL    string     `json:"watch_url,omitempty"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	Note        string     `json:"note,omitempty"`
}

func (d Deps) registerEnableSend(s *sdk.Server) {
	mcpkit.AddTool(s, &sdk.Tool{
		Name: ToolEnableSend,
		Description: "Turn sending on or off for one account. A connected account is read-only until sending is enabled. " +
			"enable=true needs the owner's passkey approval: you get status pending and an approval_url for the owner's phone; after they approve, call this tool again " +
			"(or email_list_accounts) and it switches sending on. enable=false switches it off at once. " + WriteGuidance,
		InputSchema: &jsonschema.Schema{
			Type:     "object",
			Required: []string{"account_id", "from_address", "enable"},
			Properties: map[string]*jsonschema.Schema{
				"account_id":   {Type: "string", Description: "The account's id or exact address."},
				"from_address": {Type: "string", Description: "The account's exact address, restated."},
				"enable":       {Type: "boolean", Description: "true asks for approval to enable sending; false disables it directly."},
			},
		},
	}, mcpkit.Write(), d.enableSend)
}

func (d Deps) enableSend(ctx context.Context, req *sdk.CallToolRequest, in EnableSendIn) (*sdk.CallToolResult, EnableSendOut, error) {
	audit.FromContext(ctx).SetAction(ToolEnableSend, "", "")
	owner := d.owner(req)
	if owner == "" {
		return mcpkit.ErrorResult(ctx, "unauthorized", "no signed-in owner for this request"), EnableSendOut{}, nil
	}
	if bad := d.needSend(ctx); bad != nil {
		return bad, EnableSendOut{}, nil
	}
	accts, err := d.Store.ListAccounts(ctx, owner)
	if err != nil {
		return mcpkit.ErrorResult(ctx, "internal", "could not list accounts"), EnableSendOut{}, nil
	}
	if strings.TrimSpace(in.AccountID) == "" {
		return mcpkit.ErrorResult(ctx, "needs_account", "name the account (account_id: an id or exact address); candidates: "+strings.Join(fanout.Candidates(mailOnly(accts)), ", ")), EnableSendOut{}, nil
	}
	a, err := singleAccount(accts, in.AccountID)
	if err != nil {
		if isResolveErr(err) {
			return resolveError(ctx, err), EnableSendOut{}, nil
		}
		return mcpkit.ErrorResult(ctx, "invalid_input", err.Error()), EnableSendOut{}, nil
	}
	if !sendflow.FromMatches(a, in.FromAddress) {
		return mcpkit.ErrorResult(ctx, sendflow.CodeFromMismatch,
			"from_address "+quote(in.FromAddress)+" is not the address of account "+a.ID+" ("+a.Address+"); restate the account's exact address"), EnableSendOut{}, nil
	}
	if in.Enable {
		if bad := d.refuseReadOnly(ctx, a); bad != nil {
			return bad, EnableSendOut{}, nil
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()

	if !in.Enable {
		if err := d.Send.Disable(ctx, a); err != nil {
			return sendError(ctx, err), EnableSendOut{}, nil
		}
		return nil, EnableSendOut{Status: "disabled", Account: refOf(a), SendEnabled: false, Note: "Sending is off for " + a.Address + "."}, nil
	}
	if a.SendEnabled {
		return nil, EnableSendOut{Status: "already_enabled", Account: refOf(a), SendEnabled: true}, nil
	}
	// An approval that arrived since the last call is applied first.
	if fresh, applied, err := d.Send.ApplyEnable(ctx, a); err != nil {
		return sendError(ctx, err), EnableSendOut{}, nil
	} else if applied {
		return nil, EnableSendOut{Status: "enabled", Account: refOf(fresh), SendEnabled: true, Note: "Sending is on for " + fresh.Address + "."}, nil
	}
	res, err := d.Send.RequestEnable(ctx, a, in.FromAddress)
	if err != nil {
		return sendError(ctx, err), EnableSendOut{}, nil
	}
	exp := res.ExpiresAt
	return nil, EnableSendOut{
		Status: res.Status, Account: refOf(a), RequestID: res.RequestID, ApprovalURL: res.ApprovalURL, WatchURL: mcpkit.WatchURL(res.ApprovalURL), ExpiresAt: &exp,
		Note: "Give the approval_url to the owner to open on their phone and approve with their passkey; then call email_account_enable_send again." +
			mcpkit.WatchNote("email_account_enable_send"),
	}, nil
}

// applyPendingEnables applies enable approvals that have arrived, so
// email_list_accounts shows an account the owner just approved as enabled. A
// failure leaves the account as it was.
func (d Deps) applyPendingEnables(ctx context.Context, accts []store.Account) []store.Account {
	if d.Send == nil {
		return accts
	}
	out := make([]store.Account, len(accts))
	for i, a := range accts {
		out[i] = a
		if a.SendEnabled || a.Status != store.StatusOK {
			continue
		}
		if fresh, applied, err := d.Send.ApplyEnable(ctx, a); err == nil && applied {
			fresh.IsDefault = a.IsDefault
			out[i] = fresh
		}
	}
	return out
}
