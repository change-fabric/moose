package graph

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"net/url"
	"strings"
	"time"

	"github.com/change-fabric/moose/internal/email/mailmsg"
	"github.com/change-fabric/moose/internal/email/provider"
	"github.com/change-fabric/moose/internal/graphapi"
)

// preferText asks Graph for a plain-text body, converting an HTML one itself,
// so the canonical rebuild always has the text body mailmsg requires.
const preferText = `outlook.body-content-type="text"`

// The reply headers of a message as Exchange stores them: PidTagInReplyToId and
// PidTagInternetReferences. createReply sets them on the draft, where
// internetMessageHeaders is absent (spike row "draft-reply-headers").
const (
	propInReplyTo  = "String 0x1042"
	propReferences = "String 0x1039"
)

// replyHeaders asks for both properties on a message GET.
const replyHeaders = "singleValueExtendedProperties($filter=id eq '" + propInReplyTo + "' or id eq '" + propReferences + "')"

// cleanupTimeout bounds deleting a reply draft that could not be finished.
const cleanupTimeout = 10 * time.Second

const draftSelect = "id,internetMessageId,conversationId,parentFolderId,isDraft,hasAttachments," +
	"from,toRecipients,ccRecipients,bccRecipients,subject,body,lastModifiedDateTime,sentDateTime"

// draftMsg is the slice of Graph's message resource the draft code reads.
type draftMsg struct {
	ID                   string      `json:"id"`
	InternetMessageID    string      `json:"internetMessageId"`
	ConversationID       string      `json:"conversationId"`
	ParentFolderID       string      `json:"parentFolderId"`
	IsDraft              bool        `json:"isDraft"`
	HasAttachments       bool        `json:"hasAttachments"`
	From                 *recipient  `json:"from"`
	To                   []recipient `json:"toRecipients"`
	Cc                   []recipient `json:"ccRecipients"`
	Bcc                  []recipient `json:"bccRecipients"`
	Subject              string      `json:"subject"`
	LastModifiedDateTime time.Time   `json:"lastModifiedDateTime"`
	SentDateTime         time.Time   `json:"sentDateTime"`
	Body                 *struct {
		ContentType string `json:"contentType"`
		Content     string `json:"content"`
	} `json:"body"`
	Props []struct {
		ID    string `json:"id"`
		Value string `json:"value"`
	} `json:"singleValueExtendedProperties"`
}

// prop returns the value of one extended property, or "". Graph may answer with
// the tag in another case than it was asked for.
func (m draftMsg) prop(id string) string {
	for _, p := range m.Props {
		if strings.EqualFold(p.ID, id) {
			return strings.Join(strings.Fields(p.Value), " ")
		}
	}
	return ""
}

func mkRecipients(in []mail.Address) []recipient {
	out := make([]recipient, 0, len(in))
	for _, a := range in {
		var r recipient
		r.EmailAddress.Name, r.EmailAddress.Address = a.Name, a.Address
		out = append(out, r)
	}
	return out
}

// draftJSON is the JSON body of POST /me/messages and PATCH /me/messages/{id}
// (including the PATCH that follows createReply) for an approved message. Every
// field is always written, so a PATCH replaces the draft's content rather than
// merging with it.
func draftJSON(raw []byte) ([]byte, error) {
	p, err := mailmsg.Parse(raw)
	if err != nil {
		return nil, err
	}
	body := map[string]any{
		"subject":       p.Subject,
		"body":          map[string]string{"contentType": "text", "content": p.Body},
		"from":          mkRecipients([]mail.Address{p.From})[0],
		"toRecipients":  mkRecipients(p.To),
		"ccRecipients":  mkRecipients(p.Cc),
		"bccRecipients": mkRecipients(p.Bcc),
	}
	return json.Marshal(body)
}

// canonical rebuilds a message from Graph's JSON through mailmsg.Build, so the
// bytes are a pure function of the message's fields: the same draft reads the
// same every time, whatever headers Exchange keeps for itself. Date is pinned
// to the given time (lastModifiedDateTime for a draft, sentDateTime for a Sent
// copy), and no Message-ID is written. In-Reply-To and References are kept: the
// approved bytes are staged as a new draft, and CreateDraft needs the
// In-Reply-To to put that draft in the original's conversation. A message moose
// cannot send as plain text (attachments, no recipients) is a mailmsg.Problem.
func canonical(m draftMsg, date time.Time) ([]byte, error) {
	if m.HasAttachments {
		return nil, &mailmsg.Problem{Msg: "the draft has attachments; moose sends plain-text messages without attachments only"}
	}
	if m.From == nil || m.From.EmailAddress.Address == "" {
		return nil, &mailmsg.Problem{Msg: "the draft has no From address"}
	}
	if m.Body == nil || !strings.EqualFold(m.Body.ContentType, "text") {
		return nil, &mailmsg.Problem{Msg: "the draft body is not plain text; moose sends a single text/plain part only"}
	}
	if len(m.Body.Content) > provider.MaxDraftRaw {
		return nil, provider.ErrDraftTooLarge
	}
	fmtAddrs := func(rs []recipient) []string {
		var out []string
		for _, r := range rs {
			a := mail.Address{Name: r.EmailAddress.Name, Address: r.EmailAddress.Address}
			out = append(out, a.String())
		}
		return out
	}
	from := mail.Address{Name: m.From.EmailAddress.Name, Address: m.From.EmailAddress.Address}
	raw, err := mailmsg.Build(mailmsg.Message{
		From: from.String(), To: fmtAddrs(m.To), Cc: fmtAddrs(m.Cc), Bcc: fmtAddrs(m.Bcc),
		Subject: m.Subject, Body: m.Body.Content,
		InReplyTo: m.prop(propInReplyTo), References: m.prop(propReferences),
	}, date)
	if err != nil {
		return nil, err
	}
	return raw, nil
}

func messagePath(id string) string { return "/me/messages/" + graphapi.Segment(id) }

// getDraftMsg reads one message in the shape the canonical rebuild needs.
func (c *Client) getDraftMsg(ctx context.Context, id string) (draftMsg, error) {
	var m draftMsg
	err := c.g.GetJSON(ctx, messagePath(id), url.Values{"$select": {draftSelect}, "$expand": {replyHeaders}}, http.Header{"Prefer": {preferText}}, &m)
	return m, err
}

// requireDraft returns ErrNotFound unless id names a draft. Drafts are the only
// messages moose edits or permanently deletes, so a received or sent message's
// id is never accepted here.
func (c *Client) requireDraft(ctx context.Context, id string) error {
	var m struct {
		IsDraft bool `json:"isDraft"`
	}
	if err := c.g.GetJSON(ctx, messagePath(id), url.Values{"$select": {"id,isDraft"}}, nil, &m); err != nil {
		return err
	}
	if !m.IsDraft {
		return fmt.Errorf("%w: message %s is not a draft", provider.ErrNotFound, id)
	}
	return nil
}

// sendJSON sends a JSON body with the given method (POST or PATCH) and decodes
// the answer into out when out is non-nil.
func (c *Client) sendJSON(ctx context.Context, method, path string, body []byte, out any) error {
	resp, err := c.g.Do(ctx, graphapi.Request{Method: method, Path: path, Body: bytes.NewReader(body), ContentType: "application/json"})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("graph: decode %s: %w", path, err)
	}
	return nil
}

// CreateDraft stores raw as a draft. The id is the ImmutableId, so it survives
// moves and edits. Graph cannot set In-Reply-To or References on a created
// draft, so a reply (raw names an In-Reply-To this mailbox holds outside its
// drafts) is made with POST /me/messages/{id}/createReply, which puts it in the
// original's conversation. Anything else, including a reply to a message this
// mailbox does not hold, is a plain POST /me/messages. DraftInput.ThreadID is
// not used: Graph assigns the conversation itself.
func (c *Client) CreateDraft(ctx context.Context, in provider.DraftInput) (provider.Draft, error) {
	body, err := draftJSON(in.Raw)
	if err != nil {
		return provider.Draft{}, err
	}
	p, err := mailmsg.Parse(in.Raw)
	if err != nil {
		return provider.Draft{}, err
	}
	origID, err := c.findByInternetMessageID(ctx, p.InReplyTo)
	if err != nil {
		return provider.Draft{}, err
	}
	if origID != "" {
		return c.createReply(ctx, origID, body)
	}
	var m draftMsg
	if err := c.sendJSON(ctx, http.MethodPost, "/me/messages", body, &m); err != nil {
		return provider.Draft{}, err
	}
	if m.ID == "" {
		return provider.Draft{}, errors.New("graph: create draft returned no id")
	}
	return provider.Draft{ID: m.ID, MessageID: m.InternetMessageID, ThreadID: m.ConversationID}, nil
}

// findByInternetMessageID returns the ImmutableId of a message in this mailbox
// whose internetMessageId is msgID, or "" when there is none (or msgID is
// empty). Drafts are skipped: one can share the Message-ID (an earlier draft
// of the same reply, a staging copy) and is never the message answered. The id
// is matched as it is: a quoted local part is legal, so it is not cleaned.
func (c *Client) findByInternetMessageID(ctx context.Context, msgID string) (string, error) {
	msgID = strings.TrimSpace(msgID)
	if msgID == "" {
		return "", nil
	}
	q := url.Values{
		"$filter": {"internetMessageId eq " + odataString(msgID) + " and isDraft eq false"},
		"$top":    {"1"},
		"$select": {"id"},
	}
	var res struct {
		Value []struct {
			ID string `json:"id"`
		} `json:"value"`
	}
	if err := c.g.GetJSON(ctx, "/me/messages", q, nil, &res); err != nil {
		return "", err
	}
	if len(res.Value) == 0 {
		return "", nil
	}
	return res.Value[0].ID, nil
}

// createReply makes a reply draft to origID that already carries moose's fields
// (body is the full draftJSON, sent as createReply's message parameter), so
// Graph never holds a reply with only the quoted original. The docs do not say
// whether message.body replaces the quoted original or is combined with it, so
// the draft is then patched with the same fields, which makes the body exactly
// moose's. If that PATCH fails the reply draft is deleted, under its own
// deadline because the caller's may be what failed the PATCH.
func (c *Client) createReply(ctx context.Context, origID string, body []byte) (provider.Draft, error) {
	req, err := json.Marshal(map[string]json.RawMessage{"message": body})
	if err != nil {
		return provider.Draft{}, err
	}
	var r draftMsg
	if err := c.sendJSON(ctx, http.MethodPost, messagePath(origID)+"/createReply", req, &r); err != nil {
		return provider.Draft{}, err
	}
	if r.ID == "" {
		return provider.Draft{}, errors.New("graph: createReply returned no id")
	}
	var m draftMsg
	if err := c.sendJSON(ctx, http.MethodPatch, messagePath(r.ID), body, &m); err != nil {
		dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
		defer cancel()
		if derr := c.sendJSON(dctx, http.MethodPost, messagePath(r.ID)+"/permanentDelete", nil, nil); derr != nil {
			if errors.Is(err, provider.ErrRateLimited) {
				// Callers retry a rate limit by creating the draft again, which
				// would leave one more behind each time.
				return provider.Draft{}, fmt.Errorf("graph: %v (and deleting the reply draft %s failed: %v)", err, r.ID, derr)
			}
			return provider.Draft{}, fmt.Errorf("%w (and deleting the reply draft %s failed: %v)", err, r.ID, derr)
		}
		return provider.Draft{}, err
	}
	out := provider.Draft{ID: r.ID, MessageID: m.InternetMessageID, ThreadID: m.ConversationID}
	if out.MessageID == "" {
		out.MessageID = r.InternetMessageID
	}
	if out.ThreadID == "" {
		out.ThreadID = r.ConversationID
	}
	return out, nil
}

// UpdateDraft replaces a draft's content with PATCH. The id does not change.
func (c *Client) UpdateDraft(ctx context.Context, id string, in provider.DraftInput) (provider.Draft, error) {
	body, err := draftJSON(in.Raw)
	if err != nil {
		return provider.Draft{}, err
	}
	if err := c.requireDraft(ctx, id); err != nil {
		return provider.Draft{}, err
	}
	var m draftMsg
	if err := c.sendJSON(ctx, http.MethodPatch, messagePath(id), body, &m); err != nil {
		return provider.Draft{}, err
	}
	out := provider.Draft{ID: id, MessageID: m.InternetMessageID, ThreadID: m.ConversationID}
	if m.ID != "" && m.ID != id {
		return provider.Draft{}, fmt.Errorf("graph: update changed the draft id from %q to %q", id, m.ID)
	}
	return out, nil
}

// GetDraftRaw returns the canonical rebuild of a draft: its Graph JSON run
// through mailmsg.Build with Date set to lastModifiedDateTime. It is
// deterministic for an unchanged draft and differs after any edit, which is
// what the approval snapshot and the after-send comparison need.
func (c *Client) GetDraftRaw(ctx context.Context, id string) ([]byte, error) {
	m, err := c.getDraftMsg(ctx, id)
	if err != nil {
		return nil, err
	}
	if !m.IsDraft {
		return nil, fmt.Errorf("%w: message %s is not a draft", provider.ErrNotFound, id)
	}
	return canonical(m, m.LastModifiedDateTime)
}

// DeleteDraft permanently deletes a draft (POST /messages/{id}/permanentDelete),
// so it does not linger in Deleted Items. A message that is not a draft is
// ErrNotFound and is left alone.
func (c *Client) DeleteDraft(ctx context.Context, id string) error {
	if err := c.requireDraft(ctx, id); err != nil {
		return err
	}
	return c.sendJSON(ctx, http.MethodPost, messagePath(id)+"/permanentDelete", nil, nil)
}
