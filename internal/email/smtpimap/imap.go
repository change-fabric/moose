package smtpimap

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/mail"
	"sort"
	"strings"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"github.com/change-fabric/moose/internal/email/provider"
)

const (
	// maxThread bounds the messages one GetThread reads.
	maxThread = 200
	// messageFetchCap is how much of a message GetMessage reads: the head
	// holds the text parts, and an attachment is read on its own.
	messageFetchCap = 4 << 20
	// threadFetchCap is the same bound for each message of a thread.
	threadFetchCap = 256 << 10
)

type mailboxInfo struct{ name, role string }

// session is one logged-in IMAPS connection.
type session struct {
	c       *imapclient.Client
	ctx     context.Context
	release func()
	boxes   []mailboxInfo
	loaded  bool
}

// open dials IMAP (implicit TLS or STARTTLS, verified TLS 1.2+) and logs in.
func (p *Provider) open(ctx context.Context) (*session, error) {
	conn, release, err := p.dial(ctx, p.cfg.IMAPHost, p.cfg.IMAPPort)
	if err != nil {
		return nil, err
	}
	var c *imapclient.Client
	if p.cfg.imapSecurity() == SecuritySTARTTLS {
		// NewStartTLS closes conn when the upgrade fails.
		c, err = imapclient.NewStartTLS(conn, &imapclient.Options{TLSConfig: p.tlsConfig(p.cfg.IMAPHost)})
		if err != nil {
			release()
			return nil, mapStartTLS(err)
		}
	} else {
		tc := tls.Client(conn, p.tlsConfig(p.cfg.IMAPHost))
		if err := tc.HandshakeContext(ctx); err != nil {
			_ = conn.Close()
			release()
			return nil, fmt.Errorf("smtpimap: imaps tls: %w", err)
		}
		c = imapclient.New(tc, nil)
	}
	s := &session{c: c, ctx: ctx, release: release}
	if err := c.WaitGreeting(); err != nil {
		s.close()
		return nil, mapIMAP(ctx, err)
	}
	if err := c.Login(p.cfg.Username, p.cfg.Password).Wait(); err != nil {
		s.close()
		var ie *imap.Error
		if errors.As(err, &ie) && ie.Type == imap.StatusResponseTypeNo && ie.Code != imap.ResponseCodeLimit {
			return nil, fmt.Errorf("%w: imap login: %s", provider.ErrAuth, ie.Text)
		}
		return nil, mapIMAP(ctx, err)
	}
	return s, nil
}

// mapStartTLS classifies a failed IMAP STARTTLS upgrade: a NO or BAD reply to
// STARTTLS is a server that does not offer it.
func mapStartTLS(err error) error {
	var ie *imap.Error
	if errors.As(err, &ie) && (ie.Type == imap.StatusResponseTypeNo || ie.Type == imap.StatusResponseTypeBad) {
		return ErrIMAPStartTLSRequired
	}
	return fmt.Errorf("smtpimap: imap starttls: %w", err)
}

func (s *session) close() {
	_ = s.c.Logout().Wait()
	_ = s.c.Close()
	s.release()
}

// mapIMAP classifies an IMAP failure.
func mapIMAP(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return fmt.Errorf("smtpimap: imap: %w", ctx.Err())
	}
	var ie *imap.Error
	if errors.As(err, &ie) {
		switch ie.Code {
		case imap.ResponseCodeAuthenticationFailed, imap.ResponseCodeAuthorizationFailed:
			return fmt.Errorf("%w: imap: %s", provider.ErrAuth, ie.Text)
		case imap.ResponseCodeLimit:
			return &provider.RateLimitError{RetryAfter: retryAfterHint(ie.Text), Err: ie}
		case imap.ResponseCodeNonExistent:
			return fmt.Errorf("%w: imap: %s", provider.ErrNotFound, ie.Text)
		}
	}
	return fmt.Errorf("smtpimap: imap: %w", err)
}

func (s *session) err(err error) error { return mapIMAP(s.ctx, err) }

// roleOf maps a LIST entry to a neutral mailbox id, or "" for a plain folder.
func roleOf(ld *imap.ListData) string {
	for _, a := range ld.Attrs {
		if a == imap.MailboxAttrNoSelect || a == imap.MailboxAttrNonExistent {
			return ""
		}
	}
	for _, a := range ld.Attrs {
		switch a {
		case imap.MailboxAttrSent:
			return provider.MailboxSent
		case imap.MailboxAttrDrafts:
			return provider.MailboxDraft
		case imap.MailboxAttrTrash:
			return provider.MailboxTrash
		case imap.MailboxAttrJunk:
			return provider.MailboxSpam
		}
	}
	if strings.EqualFold(ld.Mailbox, "INBOX") {
		return provider.MailboxInbox
	}
	base := strings.ToLower(ld.Mailbox)
	if ld.Delim != 0 {
		if i := strings.LastIndex(base, string(ld.Delim)); i >= 0 {
			base = base[i+1:]
		}
	}
	switch base {
	case "sent", "sent items", "sent mail", "sent messages":
		return provider.MailboxSent
	case "drafts", "draft":
		return provider.MailboxDraft
	case "trash", "deleted items", "deleted messages", "bin":
		return provider.MailboxTrash
	case "junk", "spam", "junk e-mail", "junk email":
		return provider.MailboxSpam
	}
	return ""
}

func (s *session) load() error {
	if s.loaded {
		return nil
	}
	// Proton Bridge rejects LIST ... RETURN (SPECIAL-USE) with a BAD, so ask for
	// special-use attributes only from a server that advertises them.
	caps := s.c.Caps()
	special := caps.Has(imap.CapSpecialUse) || caps.Has(imap.CapIMAP4rev2)
	list, err := s.c.List("", "*", &imap.ListOptions{ReturnSpecialUse: special}).Collect()
	if err != nil {
		return s.err(err)
	}
	for _, ld := range list {
		skip := false
		for _, a := range ld.Attrs {
			skip = skip || a == imap.MailboxAttrNoSelect || a == imap.MailboxAttrNonExistent
		}
		if skip {
			continue
		}
		role := roleOf(ld)
		// The first mailbox claiming a role keeps it.
		for _, b := range s.boxes {
			if role != "" && b.role == role {
				role = ""
			}
		}
		s.boxes = append(s.boxes, mailboxInfo{name: ld.Mailbox, role: role})
	}
	s.loaded = true
	return nil
}

func isNeutral(id string) bool {
	switch id {
	case provider.MailboxInbox, provider.MailboxSent, provider.MailboxDraft, provider.MailboxTrash, provider.MailboxSpam:
		return true
	}
	return false
}

// resolve turns a neutral id or an IMAP mailbox name into an IMAP name.
func (s *session) resolve(id string) (string, error) {
	if err := s.load(); err != nil {
		return "", err
	}
	if isNeutral(id) {
		for _, b := range s.boxes {
			if b.role == id {
				return b.name, nil
			}
		}
		if id == provider.MailboxInbox {
			return "INBOX", nil
		}
		return "", fmt.Errorf("%w: no %s mailbox on this server", provider.ErrNotFound, id)
	}
	for _, b := range s.boxes {
		if b.name == id {
			return b.name, nil
		}
	}
	return "", fmt.Errorf("%w: mailbox %q", provider.ErrNotFound, id)
}

// neutral is the id tools see for an IMAP mailbox name.
func (s *session) neutral(name string) string {
	for _, b := range s.boxes {
		if b.name == name && b.role != "" {
			return b.role
		}
	}
	return name
}

// ensure resolves a role's mailbox, creating a plain one when the server has none.
func (s *session) ensure(role, create string) (string, error) {
	name, err := s.resolve(role)
	if err == nil {
		return name, nil
	}
	if !errors.Is(err, provider.ErrNotFound) {
		return "", err
	}
	if err := s.c.Create(create, nil).Wait(); err != nil {
		return "", s.err(err)
	}
	s.boxes = append(s.boxes, mailboxInfo{name: create, role: role})
	return create, nil
}

func (s *session) selectBox(name string, readOnly bool) (*imap.SelectData, error) {
	sd, err := s.c.Select(name, &imap.SelectOptions{ReadOnly: readOnly}).Wait()
	if err != nil {
		return nil, s.err(err)
	}
	return sd, nil
}

// ListMailboxes lists the folders; special-use ones carry neutral ids.
func (p *Provider) ListMailboxes(ctx context.Context) ([]provider.Mailbox, error) {
	s, err := p.open(ctx)
	if err != nil {
		return nil, err
	}
	defer s.close()
	if err := s.load(); err != nil {
		return nil, err
	}
	out := make([]provider.Mailbox, 0, len(s.boxes))
	for _, b := range s.boxes {
		id := b.name
		if b.role != "" {
			id = b.role
		}
		out = append(out, provider.Mailbox{ID: id, Name: b.name, System: b.role != ""})
	}
	return out, nil
}

// Search translates q to IMAP SEARCH. Results are newest first by UID; the
// cursor is the last UID returned. An empty Mailbox searches INBOX.
func (p *Provider) Search(ctx context.Context, q provider.Query) (provider.SearchResult, error) {
	s, err := p.open(ctx)
	if err != nil {
		return provider.SearchResult{}, err
	}
	defer s.close()
	box := q.Mailbox
	if box == "" {
		box = provider.MailboxInbox
	}
	name, err := s.resolve(box)
	if err != nil {
		return provider.SearchResult{}, err
	}
	sd, err := s.selectBox(name, true)
	if err != nil {
		return provider.SearchResult{}, err
	}
	crit := &imap.SearchCriteria{}
	addHeader := func(k, v string) {
		if v != "" {
			crit.Header = append(crit.Header, imap.SearchCriteriaHeaderField{Key: k, Value: v})
		}
	}
	addHeader("From", q.From)
	addHeader("To", q.To)
	addHeader("Subject", q.Subject)
	if q.Text != "" {
		crit.Text = []string{q.Text}
	}
	crit.Since, crit.Before = q.After, q.Before
	if q.Unread {
		crit.NotFlag = []imap.Flag{imap.FlagSeen}
	}
	if q.HasAttachment {
		// Server-side narrowing; the body structure confirms below.
		addHeader("Content-Type", "multipart/mixed")
	}
	if q.Cursor != "" {
		v, last, err := parseCursor(q.Cursor)
		if err != nil {
			return provider.SearchResult{}, err
		}
		if v != sd.UIDValidity {
			return provider.SearchResult{}, fmt.Errorf("%w: cursor is from an earlier state of the mailbox", provider.ErrInvalidQuery)
		}
		if last <= 1 {
			return provider.SearchResult{}, nil
		}
		crit.UID = []imap.UIDSet{{imap.UIDRange{Start: 1, Stop: last - 1}}}
	}
	data, err := s.c.UIDSearch(crit, nil).Wait()
	if err != nil {
		return provider.SearchResult{}, s.err(err)
	}
	uids := data.AllUIDs()
	sort.Slice(uids, func(i, j int) bool { return uids[i] > uids[j] })
	limit := q.Limit
	if limit <= 0 || limit > provider.MaxFetch {
		limit = provider.MaxFetch
	}
	var res provider.SearchResult
	if len(uids) > limit {
		uids = uids[:limit]
		res.NextCursor = encodeCursor(sd.UIDValidity, uids[len(uids)-1])
	}
	msgs, err := s.fetchMessages(name, sd.UIDValidity, uids, 0)
	if err != nil {
		return provider.SearchResult{}, err
	}
	for _, m := range msgs {
		if q.HasAttachment && !m.HasAttachments {
			continue
		}
		res.Messages = append(res.Messages, m)
	}
	return res, nil
}

// fetchMessages reads uids from the selected mailbox. bodyCap 0 reads headers
// only (a search result); otherwise it reads up to bodyCap bytes of each
// message and fills the body and attachment list. The result is newest first
// in the order of uids.
func (s *session) fetchMessages(name string, validity uint32, uids []imap.UID, bodyCap uint32) ([]provider.Message, error) {
	if len(uids) == 0 {
		return nil, nil
	}
	var set imap.UIDSet
	set.AddNum(uids...)
	section := &imap.FetchItemBodySection{Specifier: imap.PartSpecifierHeader, Peek: true}
	if bodyCap > 0 {
		section = &imap.FetchItemBodySection{Peek: true, Partial: &imap.SectionPartial{Offset: 0, Size: int64(bodyCap)}}
	}
	bufs, err := s.c.Fetch(set, &imap.FetchOptions{
		UID: true, Flags: true, InternalDate: true,
		BodyStructure: &imap.FetchItemBodyStructure{Extended: true},
		BodySection:   []*imap.FetchItemBodySection{section},
	}).Collect()
	if err != nil {
		return nil, s.err(err)
	}
	byUID := map[imap.UID]*imapclient.FetchMessageBuffer{}
	for _, b := range bufs {
		byUID[b.UID] = b
	}
	var out []provider.Message
	for _, u := range uids {
		b := byUID[u]
		if b == nil || len(b.BodySection) == 0 {
			continue
		}
		m, err := s.buildMessage(name, validity, b, bodyCap > 0)
		if err != nil {
			continue // an unparseable message is skipped, not fatal
		}
		out = append(out, m)
	}
	return out, nil
}

func hasFlag(flags []imap.Flag, f imap.Flag) bool {
	for _, x := range flags {
		if strings.EqualFold(string(x), string(f)) {
			return true
		}
	}
	return false
}

func (s *session) buildMessage(name string, validity uint32, b *imapclient.FetchMessageBuffer, full bool) (provider.Message, error) {
	raw := b.BodySection[0].Bytes
	hdr, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return provider.Message{}, err
	}
	h := hdr.Header
	date, err := h.Date()
	if err != nil {
		date = b.InternalDate
	}
	from := parseAddresses(h, "From")
	var fromAddr provider.Address
	if len(from) > 0 {
		fromAddr = from[0]
	}
	atts := attachments(b.BodyStructure)
	m := provider.Message{
		ID:             messageID(name, validity, b.UID),
		ThreadID:       threadIDFromHeader(h),
		Mailboxes:      []string{s.neutral(name)},
		From:           fromAddr,
		To:             parseAddresses(h, "To"),
		Cc:             parseAddresses(h, "Cc"),
		Subject:        decodeHeader(h.Get("Subject")),
		Date:           date,
		RFCMessageID:   strings.TrimSpace(h.Get("Message-Id")),
		References:     strings.TrimSpace(h.Get("References")),
		Unread:         !hasFlag(b.Flags, imap.FlagSeen),
		HasAttachments: len(atts) > 0,
	}
	if full {
		m.BodyText, m.BodyHTML = bodies(raw)
		m.Attachments = atts
	}
	return m, nil
}

// GetMessage reads one message with BODY.PEEK, so it never sets \Seen.
func (p *Provider) GetMessage(ctx context.Context, id string) (provider.Message, error) {
	s, err := p.open(ctx)
	if err != nil {
		return provider.Message{}, err
	}
	defer s.close()
	name, validity, uid, err := parseMessageID(id)
	if err != nil {
		return provider.Message{}, err
	}
	if err := s.load(); err != nil {
		return provider.Message{}, err
	}
	sd, err := s.selectBox(name, true)
	if err != nil {
		return provider.Message{}, err
	}
	if sd.UIDValidity != validity {
		return provider.Message{}, fmt.Errorf("%w: message %s (the mailbox was renumbered)", provider.ErrNotFound, id)
	}
	msgs, err := s.fetchMessages(name, validity, []imap.UID{uid}, messageFetchCap)
	if err != nil {
		return provider.Message{}, err
	}
	if len(msgs) == 0 {
		return provider.Message{}, fmt.Errorf("%w: message %s", provider.ErrNotFound, id)
	}
	return msgs[0], nil
}

// GetThread gathers the conversation client-side: messages in INBOX and Sent
// whose Message-ID, References or In-Reply-To carry the root Message-ID, at
// most maxThread, oldest first.
func (p *Provider) GetThread(ctx context.Context, id string) (provider.Thread, error) {
	s, err := p.open(ctx)
	if err != nil {
		return provider.Thread{}, err
	}
	defer s.close()
	root, err := parseThreadID(id)
	if err != nil {
		return provider.Thread{}, err
	}
	var msgs []provider.Message
	for _, role := range []string{provider.MailboxInbox, provider.MailboxSent} {
		name, err := s.resolve(role)
		if err != nil {
			if errors.Is(err, provider.ErrNotFound) {
				continue
			}
			return provider.Thread{}, err
		}
		sd, err := s.selectBox(name, true)
		if err != nil {
			return provider.Thread{}, err
		}
		field := func(k string) imap.SearchCriteria {
			return imap.SearchCriteria{Header: []imap.SearchCriteriaHeaderField{{Key: k, Value: root}}}
		}
		refs := imap.SearchCriteria{Or: [][2]imap.SearchCriteria{{field("References"), field("In-Reply-To")}}}
		crit := &imap.SearchCriteria{Or: [][2]imap.SearchCriteria{{field("Message-ID"), refs}}}
		data, err := s.c.UIDSearch(crit, nil).Wait()
		if err != nil {
			return provider.Thread{}, s.err(err)
		}
		uids := data.AllUIDs()
		sort.Slice(uids, func(i, j int) bool { return uids[i] > uids[j] })
		if room := maxThread - len(msgs); len(uids) > room {
			uids = uids[:room]
		}
		got, err := s.fetchMessages(name, sd.UIDValidity, uids, threadFetchCap)
		if err != nil {
			return provider.Thread{}, err
		}
		for _, m := range got {
			if m.ThreadID == id || m.RFCMessageID == root {
				msgs = append(msgs, m)
			}
		}
	}
	if len(msgs) == 0 {
		return provider.Thread{}, fmt.Errorf("%w: thread %s", provider.ErrNotFound, id)
	}
	sort.SliceStable(msgs, func(i, j int) bool {
		if !msgs[i].Date.Equal(msgs[j].Date) {
			return msgs[i].Date.Before(msgs[j].Date)
		}
		return msgs[i].ID < msgs[j].ID
	})
	return provider.Thread{ID: id, Messages: msgs}, nil
}

// OpenAttachment reads one MIME part with BODY.PEEK[<part>] and decodes it.
func (p *Provider) OpenAttachment(ctx context.Context, messageID, attachmentID string) (io.ReadCloser, provider.AttachmentMeta, error) {
	s, err := p.open(ctx)
	if err != nil {
		return nil, provider.AttachmentMeta{}, err
	}
	defer s.close()
	name, validity, uid, err := parseMessageID(messageID)
	if err != nil {
		return nil, provider.AttachmentMeta{}, err
	}
	path, ok := parsePartPath(attachmentID)
	if !ok {
		return nil, provider.AttachmentMeta{}, fmt.Errorf("%w: attachment %q", provider.ErrNotFound, attachmentID)
	}
	if err := s.load(); err != nil {
		return nil, provider.AttachmentMeta{}, err
	}
	sd, err := s.selectBox(name, true)
	if err != nil {
		return nil, provider.AttachmentMeta{}, err
	}
	if sd.UIDValidity != validity {
		return nil, provider.AttachmentMeta{}, fmt.Errorf("%w: message %s (the mailbox was renumbered)", provider.ErrNotFound, messageID)
	}
	var set imap.UIDSet
	set.AddNum(uid)
	bufs, err := s.c.Fetch(set, &imap.FetchOptions{UID: true, BodyStructure: &imap.FetchItemBodyStructure{Extended: true}}).Collect()
	if err != nil {
		return nil, provider.AttachmentMeta{}, s.err(err)
	}
	if len(bufs) == 0 {
		return nil, provider.AttachmentMeta{}, fmt.Errorf("%w: message %s", provider.ErrNotFound, messageID)
	}
	sp := findPart(bufs[0].BodyStructure, path)
	if sp == nil || !isAttachment(sp) {
		return nil, provider.AttachmentMeta{}, fmt.Errorf("%w: attachment %q", provider.ErrNotFound, attachmentID)
	}
	meta := provider.AttachmentMeta{ID: attachmentID, Filename: sp.Filename(), MIMEType: sp.MediaType(), Size: decodedSize(sp)}
	if meta.Size > provider.MaxAttachment {
		return nil, meta, fmt.Errorf("%w: %d bytes", provider.ErrTooLarge, meta.Size)
	}
	part := &imap.FetchItemBodySection{Part: path, Peek: true}
	got, err := s.c.Fetch(set, &imap.FetchOptions{UID: true, BodySection: []*imap.FetchItemBodySection{part}}).Collect()
	if err != nil {
		return nil, meta, s.err(err)
	}
	if len(got) == 0 || len(got[0].BodySection) == 0 {
		return nil, meta, fmt.Errorf("%w: attachment %q", provider.ErrNotFound, attachmentID)
	}
	data, err := io.ReadAll(io.LimitReader(decodePart(sp.Encoding, got[0].BodySection[0].Bytes), provider.MaxAttachment+1))
	if err != nil {
		return nil, meta, fmt.Errorf("smtpimap: decode attachment: %w", err)
	}
	if len(data) > provider.MaxAttachment {
		return nil, meta, fmt.Errorf("%w: over %d bytes", provider.ErrTooLarge, provider.MaxAttachment)
	}
	meta.Size = int64(len(data))
	return io.NopCloser(bytes.NewReader(data)), meta, nil
}

// appendSent files raw in the Sent mailbox, flagged \Seen.
func (p *Provider) appendSent(ctx context.Context, raw []byte) error {
	s, err := p.open(ctx)
	if err != nil {
		return err
	}
	defer s.close()
	name, err := s.ensure(provider.MailboxSent, "Sent")
	if err != nil {
		return err
	}
	_, err = s.appendRaw(name, raw, []imap.Flag{imap.FlagSeen})
	return err
}

func (s *session) appendRaw(name string, raw []byte, flags []imap.Flag) (*imap.AppendData, error) {
	cmd := s.c.Append(name, int64(len(raw)), &imap.AppendOptions{Flags: flags, Time: time.Now()})
	if _, err := cmd.Write(raw); err != nil {
		_ = cmd.Close()
		return nil, s.err(err)
	}
	if err := cmd.Close(); err != nil {
		return nil, s.err(err)
	}
	data, err := cmd.Wait()
	if err != nil {
		return nil, s.err(err)
	}
	return data, nil
}
