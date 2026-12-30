// Package gmail implements provider.Provider on the Gmail REST API.
package gmail

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"strconv"
	"strings"
	"time"

	"google.golang.org/api/gmail/v1"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"

	"github.com/change-fabric/moose/internal/email/provider"
)

const (
	userMe         = "me"
	defaultLimit   = 25
	maxLimit       = provider.MaxFetch
	maxAttachBytes = provider.MaxAttachment
)

// Client is one connected Gmail account.
type Client struct {
	svc *gmail.Service
}

var _ provider.Provider = (*Client)(nil)

// New builds a Client. Pass option.WithTokenSource (or WithHTTPClient) for
// credentials, and option.WithEndpoint to point at an httptest server.
func New(ctx context.Context, opts ...option.ClientOption) (*Client, error) {
	svc, err := gmail.NewService(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("gmail: %w", err)
	}
	return &Client{svc: svc}, nil
}

// Capabilities reports Gmail's features. Sends use messages.send on stored
// bytes, so NativeDraftSend is false.
func (c *Client) Capabilities() provider.Capabilities {
	return provider.Capabilities{Threads: true, Labels: true, SearchDialect: provider.DialectGmail}
}

// Profile identifies the authorized mailbox.
type Profile struct {
	// Address is the account's primary address as Gmail reports it.
	Address string
	// DisplayName is the account's sender name, best effort: empty when the
	// sendAs settings cannot be read.
	DisplayName string
}

// Profile returns the mailbox address (users.getProfile, covered by
// gmail.readonly) and, best effort, its sender display name from the sendAs
// list. A failure of the display name lookup is not an error.
func (c *Client) Profile(ctx context.Context) (Profile, error) {
	p, err := c.svc.Users.GetProfile(userMe).Context(ctx).Do()
	if err != nil {
		return Profile{}, mapErr(err)
	}
	if p.EmailAddress == "" {
		return Profile{}, errors.New("gmail: profile has no email address")
	}
	out := Profile{Address: p.EmailAddress}
	if sa, err := c.svc.Users.Settings.SendAs.List(userMe).Context(ctx).Do(); err == nil {
		for _, s := range sa.SendAs {
			if strings.EqualFold(s.SendAsEmail, p.EmailAddress) {
				out.DisplayName = s.DisplayName
				break
			}
		}
	}
	return out, nil
}

func (c *Client) ListMailboxes(ctx context.Context) ([]provider.Mailbox, error) {
	res, err := c.svc.Users.Labels.List(userMe).Context(ctx).Do()
	if err != nil {
		return nil, mapErr(err)
	}
	out := make([]provider.Mailbox, 0, len(res.Labels))
	for _, l := range res.Labels {
		out = append(out, provider.Mailbox{ID: l.Id, Name: l.Name, System: l.Type == "system"})
	}
	return out, nil
}

func (c *Client) Search(ctx context.Context, q provider.Query) (provider.SearchResult, error) {
	limit := q.Limit
	switch {
	case limit <= 0:
		limit = defaultLimit
	case limit > maxLimit:
		limit = maxLimit
	}
	call := c.svc.Users.Messages.List(userMe).Context(ctx).MaxResults(int64(limit))
	if s := CompileQuery(q); s != "" {
		call = call.Q(s)
	}
	if q.Cursor != "" {
		call = call.PageToken(q.Cursor)
	}
	res, err := call.Do()
	if err != nil {
		return provider.SearchResult{}, mapErr(err)
	}
	out := provider.SearchResult{NextCursor: res.NextPageToken}
	for _, ref := range res.Messages {
		m, err := c.svc.Users.Messages.Get(userMe, ref.Id).Format("metadata").
			MetadataHeaders("From", "To", "Cc", "Subject", "Date").Context(ctx).Do()
		if err != nil {
			return provider.SearchResult{}, mapErr(err)
		}
		msg := convert(m)
		msg.HasAttachments = q.HasAttachment || payloadHasAttachment(m.Payload)
		out.Messages = append(out.Messages, msg)
	}
	return out, nil
}

// payloadHasAttachment reads a metadata payload. When the part tree is
// present, any part with a filename or attachment id counts, signatures
// excepted. Without parts, a top-level multipart/mixed is the best guess.
func payloadHasAttachment(p *gmail.MessagePart) bool {
	if p == nil {
		return false
	}
	if len(p.Parts) == 0 {
		return p.MimeType == "multipart/mixed"
	}
	var walk func(*gmail.MessagePart) bool
	walk = func(part *gmail.MessagePart) bool {
		switch part.MimeType {
		case "application/pkcs7-signature", "application/x-pkcs7-signature", "application/pgp-signature":
			return false
		}
		if part.Filename != "" || (part.Body != nil && part.Body.AttachmentId != "") {
			return true
		}
		for _, c := range part.Parts {
			if walk(c) {
				return true
			}
		}
		return false
	}
	return walk(p)
}

func (c *Client) GetMessage(ctx context.Context, id string) (provider.Message, error) {
	m, err := c.svc.Users.Messages.Get(userMe, id).Format("full").Context(ctx).Do()
	if err != nil {
		return provider.Message{}, mapErr(err)
	}
	return convert(m), nil
}

func (c *Client) GetThread(ctx context.Context, id string) (provider.Thread, error) {
	t, err := c.svc.Users.Threads.Get(userMe, id).Format("full").Context(ctx).Do()
	if err != nil {
		return provider.Thread{}, mapErr(err)
	}
	out := provider.Thread{ID: t.Id}
	for _, m := range t.Messages {
		out.Messages = append(out.Messages, convert(m))
	}
	return out, nil
}

// OpenAttachment reads the message again to turn the part id into the
// attachmentId Gmail wants, because that one changes on every read.
func (c *Client) OpenAttachment(ctx context.Context, messageID, attachmentID string) (io.ReadCloser, provider.AttachmentMeta, error) {
	m, err := c.svc.Users.Messages.Get(userMe, messageID).Format("full").Context(ctx).Do()
	if err != nil {
		return nil, provider.AttachmentMeta{}, mapErr(err)
	}
	part := findAttachment(m.Payload, attachmentID)
	if part == nil {
		return nil, provider.AttachmentMeta{}, fmt.Errorf("%w: attachment %s on message %s", provider.ErrNotFound, attachmentID, messageID)
	}
	meta := attachmentMeta(part)
	if meta.Size > maxAttachBytes {
		return nil, provider.AttachmentMeta{}, fmt.Errorf("%w: %d bytes, limit %d", provider.ErrTooLarge, meta.Size, maxAttachBytes)
	}
	body, err := c.svc.Users.Messages.Attachments.Get(userMe, messageID, part.Body.AttachmentId).Context(ctx).Do()
	if err != nil {
		return nil, provider.AttachmentMeta{}, mapErr(err)
	}
	data, err := decode(body.Data)
	if err != nil {
		return nil, provider.AttachmentMeta{}, fmt.Errorf("gmail: attachment data: %w", err)
	}
	return io.NopCloser(bytes.NewReader(data)), meta, nil
}

func (c *Client) CreateDraft(ctx context.Context, in provider.DraftInput) (provider.Draft, error) {
	d, err := c.svc.Users.Drafts.Create(userMe, draftBody("", in)).Context(ctx).Do()
	if err != nil {
		return provider.Draft{}, mapErr(err)
	}
	return convertDraft(d), nil
}

func (c *Client) UpdateDraft(ctx context.Context, id string, in provider.DraftInput) (provider.Draft, error) {
	d, err := c.svc.Users.Drafts.Update(userMe, id, draftBody(id, in)).Context(ctx).Do()
	if err != nil {
		return provider.Draft{}, mapErr(err)
	}
	return convertDraft(d), nil
}

func (c *Client) GetDraftRaw(ctx context.Context, id string) ([]byte, error) {
	// A metadata read carries the size without the content, so an oversized
	// draft is refused before its bytes are downloaded.
	meta, err := c.svc.Users.Drafts.Get(userMe, id).Format("minimal").Context(ctx).Do()
	if err != nil {
		return nil, mapErr(err)
	}
	if meta.Message != nil && meta.Message.SizeEstimate > provider.MaxDraftRaw {
		return nil, fmt.Errorf("%w: draft %s is about %d bytes", provider.ErrDraftTooLarge, id, meta.Message.SizeEstimate)
	}
	d, err := c.svc.Users.Drafts.Get(userMe, id).Format("raw").Context(ctx).Do()
	if err != nil {
		return nil, mapErr(err)
	}
	if d.Message == nil {
		return nil, fmt.Errorf("%w: draft %s has no message", provider.ErrNotFound, id)
	}
	if len(d.Message.Raw) > base64.RawURLEncoding.EncodedLen(provider.MaxDraftRaw)+4 {
		return nil, fmt.Errorf("%w: draft %s", provider.ErrDraftTooLarge, id)
	}
	raw, err := decode(d.Message.Raw)
	if err != nil {
		return nil, fmt.Errorf("gmail: draft data: %w", err)
	}
	if len(raw) > provider.MaxDraftRaw {
		return nil, fmt.Errorf("%w: draft %s", provider.ErrDraftTooLarge, id)
	}
	return stripLeadingReceived(raw), nil
}

// stripLeadingReceived drops the Received trace header Gmail prepends to a
// stored draft ("Received: from ... by gmailapi.google.com with HTTPREST").
// Only Received lines at the very top of the header block are removed, with
// their folded continuations; any other unexpected header is left for the
// send checks to refuse.
func stripLeadingReceived(raw []byte) []byte {
	rest := raw
	for {
		if len(rest) < 9 || !strings.EqualFold(string(rest[:9]), "Received:") {
			return rest
		}
		for {
			i := bytes.IndexByte(rest, '\n')
			if i < 0 {
				return raw
			}
			rest = rest[i+1:]
			if len(rest) == 0 || (rest[0] != ' ' && rest[0] != '\t') {
				break
			}
		}
	}
}

func (c *Client) DeleteDraft(ctx context.Context, id string) error {
	return mapErr(c.svc.Users.Drafts.Delete(userMe, id).Context(ctx).Do())
}

func (c *Client) SendDraft(ctx context.Context, raw []byte, threadID string) (provider.SentMessage, error) {
	m, err := c.svc.Users.Messages.Send(userMe, &gmail.Message{
		Raw:      base64.URLEncoding.EncodeToString(raw),
		ThreadId: threadID,
	}).Context(ctx).Do()
	if err != nil {
		return provider.SentMessage{}, mapErr(err)
	}
	return provider.SentMessage{MessageID: m.Id, ThreadID: m.ThreadId}, nil
}

func draftBody(id string, in provider.DraftInput) *gmail.Draft {
	return &gmail.Draft{Id: id, Message: &gmail.Message{
		Raw:      base64.URLEncoding.EncodeToString(in.Raw),
		ThreadId: in.ThreadID,
	}}
}

func convertDraft(d *gmail.Draft) provider.Draft {
	out := provider.Draft{ID: d.Id}
	if d.Message != nil {
		out.MessageID, out.ThreadID = d.Message.Id, d.Message.ThreadId
	}
	return out
}

// convert maps a Gmail message to the neutral type. text/plain parts feed
// BodyText and text/html parts feed BodyHTML (raw; tools convert it to text).
func convert(m *gmail.Message) provider.Message {
	out := provider.Message{ID: m.Id, ThreadID: m.ThreadId, Snippet: m.Snippet, Mailboxes: m.LabelIds}
	for _, l := range m.LabelIds {
		if l == "UNREAD" {
			out.Unread = true
		}
	}
	if m.InternalDate > 0 {
		out.Date = time.UnixMilli(m.InternalDate).UTC()
	}
	if p := m.Payload; p != nil {
		for _, h := range p.Headers {
			switch strings.ToLower(h.Name) {
			case "from":
				out.From = parseAddr(h.Value)
			case "to":
				out.To = parseAddrs(h.Value)
			case "cc":
				out.Cc = parseAddrs(h.Value)
			case "subject":
				out.Subject = h.Value
			case "message-id":
				out.RFCMessageID = strings.TrimSpace(h.Value)
			case "references":
				out.References = strings.TrimSpace(h.Value)
			case "date":
				if t, err := mail.ParseDate(h.Value); err == nil {
					out.Date = t.UTC()
				}
			}
		}
		var body, html strings.Builder
		walk(p, &out, &body, &html)
		out.BodyText, out.BodyHTML = body.String(), html.String()
	}
	return out
}

func walk(p *gmail.MessagePart, out *provider.Message, body, html *strings.Builder) {
	switch {
	case isAttachment(p):
		out.Attachments = append(out.Attachments, attachmentMeta(p))
	case strings.HasPrefix(p.MimeType, "text/plain") && p.Body != nil && p.Body.Data != "":
		if b, err := decode(p.Body.Data); err == nil {
			body.Write(b)
		}
	case strings.HasPrefix(p.MimeType, "text/html") && p.Body != nil && p.Body.Data != "":
		if b, err := decode(p.Body.Data); err == nil {
			html.Write(b)
		}
	}
	for _, c := range p.Parts {
		walk(c, out, body, html)
	}
}

func isAttachment(p *gmail.MessagePart) bool {
	return p.Filename != "" && p.Body != nil && p.Body.AttachmentId != ""
}

// rootPartID names the top-level part, whose partId Gmail leaves empty. It is
// the attachment when a message is a single file with no body.
const rootPartID = "root"

// attachmentMeta identifies an attachment by its partId, which never changes.
func attachmentMeta(p *gmail.MessagePart) provider.AttachmentMeta {
	id := p.PartId
	if id == "" {
		id = rootPartID
	}
	return provider.AttachmentMeta{ID: id, Filename: p.Filename, MIMEType: p.MimeType, Size: p.Body.Size}
}

func findAttachment(p *gmail.MessagePart, id string) *gmail.MessagePart {
	if p == nil {
		return nil
	}
	if isAttachment(p) && attachmentMeta(p).ID == id {
		return p
	}
	for _, c := range p.Parts {
		if found := findAttachment(c, id); found != nil {
			return found
		}
	}
	return nil
}

func parseAddr(s string) provider.Address {
	a, err := mail.ParseAddress(s)
	if err != nil {
		return provider.Address{Email: strings.TrimSpace(s)}
	}
	return provider.Address{Name: a.Name, Email: a.Address}
}

func parseAddrs(s string) []provider.Address {
	list, err := mail.ParseAddressList(s)
	if err != nil {
		if strings.TrimSpace(s) == "" {
			return nil
		}
		return []provider.Address{{Email: strings.TrimSpace(s)}}
	}
	out := make([]provider.Address, 0, len(list))
	for _, a := range list {
		out = append(out, provider.Address{Name: a.Name, Email: a.Address})
	}
	return out
}

// decode accepts Gmail's base64url with or without padding.
func decode(s string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
}

// rateLimited builds the typed rate-limit error, carrying Retry-After when
// Google sent it as whole seconds or an HTTP date.
func rateLimited(ge *googleapi.Error, cause error) error {
	return &provider.RateLimitError{RetryAfter: parseRetryAfter(ge.Header.Get("Retry-After"), time.Now()), Err: cause}
}

// parseRetryAfter reads a Retry-After value (seconds or HTTP date). Anything
// unusable is zero, meaning no hint.
func parseRetryAfter(v string, now time.Time) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if n, err := strconv.Atoi(v); err == nil {
		if n < 0 {
			return 0
		}
		return time.Duration(n) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := t.Sub(now); d > 0 {
			return d
		}
	}
	return 0
}

// mapErr turns Google API errors into the provider sentinels.
func mapErr(err error) error {
	if err == nil {
		return nil
	}
	var ge *googleapi.Error
	if errors.As(err, &ge) {
		switch ge.Code {
		case http.StatusNotFound:
			return fmt.Errorf("%w: %v", provider.ErrNotFound, err)
		case http.StatusUnauthorized:
			return fmt.Errorf("%w: %v", provider.ErrAuth, err)
		case http.StatusBadRequest:
			// Google's answer for an account whose Gmail is off or was never
			// there. Its other precondition failures do not say that.
			if strings.Contains(strings.ToLower(ge.Message), "mail service not enabled") {
				return fmt.Errorf("%w: %w: %v", provider.ErrNoMailbox, provider.ErrRejected, err)
			}
			return fmt.Errorf("%w: %v", provider.ErrInvalidQuery, err)
		case http.StatusTooManyRequests:
			return rateLimited(ge, err)
		case http.StatusForbidden:
			for _, e := range ge.Errors {
				if e.Reason == "rateLimitExceeded" || e.Reason == "userRateLimitExceeded" {
					return rateLimited(ge, err)
				}
			}
		}
		if ge.Code >= 400 && ge.Code < 500 {
			return fmt.Errorf("%w: HTTP %s: %v", provider.ErrRejected, strconv.Itoa(ge.Code), err)
		}
		if ge.Code >= 500 {
			return fmt.Errorf("%w: gmail: HTTP %s: %w", provider.ErrUnavailable, strconv.Itoa(ge.Code), err)
		}
		return fmt.Errorf("gmail: HTTP %s: %w", strconv.Itoa(ge.Code), err)
	}
	return fmt.Errorf("gmail: %w", err)
}
