package smtpimap

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"net/mail"
	"net/textproto"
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
	// snippetFetchCap is how much of each message a search reads for its
	// snippet.
	snippetFetchCap = 16 << 10
)

// rawFallbackCap bounds the whole-message read (BODY.PEEK[]) used when the
// server's body structure cannot be parsed: room for one MaxAttachment in
// base64 plus messageFetchCap for the rest. A var so tests can lower it.
var rawFallbackCap int64 = provider.MaxAttachment*4/3 + messageFetchCap

// mailboxInfo is one selectable mailbox. all marks the mailbox that holds
// every message (special-use \All, or a folder named "All Mail" as Proton
// Mail Bridge and Gmail name it).
type mailboxInfo struct {
	name, role string
	all        bool
}

// session is one logged-in IMAPS connection.
type session struct {
	p       *Provider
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
	s := &session{p: p, c: c, ctx: ctx, release: release}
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
		s.boxes = append(s.boxes, mailboxInfo{name: ld.Mailbox, role: role, all: isAllMail(ld)})
	}
	s.loaded = true
	return nil
}

// isAllMail reports the mailbox that holds every message, sent mail included.
func isAllMail(ld *imap.ListData) bool {
	for _, a := range ld.Attrs {
		if a == imap.MailboxAttrAll {
			return true
		}
	}
	base := ld.Mailbox
	if ld.Delim != 0 {
		if i := strings.LastIndex(base, string(ld.Delim)); i >= 0 {
			base = base[i+1:]
		}
	}
	return strings.EqualFold(base, "All Mail")
}

// searchBox is the mailbox a search with no mailbox reads: the all-mail
// mailbox when the server has one, so the account's own sent mail is found
// too, else INBOX.
func (s *session) searchBox() (string, error) {
	if err := s.load(); err != nil {
		return "", err
	}
	for _, b := range s.boxes {
		if b.all {
			return b.name, nil
		}
	}
	return s.resolve(provider.MailboxInbox)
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
	var name string
	if q.Mailbox == "" {
		name, err = s.searchBox()
	} else {
		name, err = s.resolve(q.Mailbox)
	}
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
	top := imap.UID(0) // 0: no UIDNEXT, search the whole mailbox at once
	if sd.UIDNext > 1 {
		top = sd.UIDNext - 1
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
		top = last - 1
	}
	limit := q.Limit
	if limit <= 0 || limit > provider.MaxFetch {
		limit = provider.MaxFetch
	}
	uids, below, err := s.searchNewest(*crit, top, limit)
	if err != nil {
		return provider.SearchResult{}, err
	}
	sort.Slice(uids, func(i, j int) bool { return uids[i] > uids[j] })
	var res provider.SearchResult
	if len(uids) > limit {
		uids = uids[:limit]
		res.NextCursor = encodeCursor(sd.UIDValidity, uids[len(uids)-1])
	} else if below > 1 {
		res.NextCursor = encodeCursor(sd.UIDValidity, below)
	}
	msgs, err := s.fetchMessages(name, sd.UIDValidity, uids, snippetFetchCap, false, false)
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

// searchWindow is how many of the newest UIDs the first search step covers,
// and searchReserve the time left for fetching headers after the last step.
// Vars so tests can shrink them.
var (
	searchWindow  imap.UID = 2000
	searchReserve          = 1500 * time.Millisecond
)

// searchNewest runs crit over the newest UIDs first, from top down, in steps
// that grow fourfold. A cold Proton Bridge reads every message a search
// covers, so one search over a 20,000 message mailbox can outlast the
// deadline and return nothing. searchNewest stops once it has more than
// limit hits, has reached UID 1, or the next step would not finish before
// the deadline less searchReserve. below is the lowest UID searched when it
// stopped early (the rest is below it), or 0. top 0 searches all at once.
func (s *session) searchNewest(crit imap.SearchCriteria, top imap.UID, limit int) (uids []imap.UID, below imap.UID, err error) {
	if top == 0 {
		data, err := s.c.UIDSearch(&crit, nil).Wait()
		if err != nil {
			return nil, 0, s.err(err)
		}
		return data.AllUIDs(), 0, nil
	}
	deadline, hasDeadline := s.ctx.Deadline()
	for hi, w := top, searchWindow; ; w *= 4 {
		lo := imap.UID(1)
		if hi > w {
			lo = hi - w + 1
		}
		step := crit
		step.UID = []imap.UIDSet{{imap.UIDRange{Start: lo, Stop: hi}}}
		start := time.Now()
		data, err := s.c.UIDSearch(&step, nil).Wait()
		if err != nil {
			return nil, 0, s.err(err)
		}
		uids = append(uids, data.AllUIDs()...)
		if lo == 1 {
			return uids, 0, nil
		}
		if len(uids) > limit || hasDeadline && time.Since(start)*4 > time.Until(deadline)-searchReserve {
			return uids, lo, nil
		}
		hi = lo - 1
	}
}

// fetchMessages reads uids from the selected mailbox, up to bodyCap bytes of
// each message, and fills the snippet. full also fills the body and the
// attachment list; a search reads a short prefix for the snippet only. The result is newest first
// in the order of uids.
//
// It asks for the basic BODY structure, not BODYSTRUCTURE: Proton Bridge
// sends extension data the imap library cannot parse. The basic form has no
// Content-Disposition, so a full read takes disposition and filename from the
// raw part headers. When even the basic structure fails to parse, the
// connection is gone; fetchMessages reconnects and reads each message whole
// with BODY.PEEK[] (see fetchRawMessage). strict is for a single-message read:
// a message too large to read whole fails it with ErrTooLarge. Otherwise
// (search, thread) such a message is skipped and counted in the log.
func (s *session) fetchMessages(name string, validity uint32, uids []imap.UID, bodyCap uint32, full, strict bool) ([]provider.Message, error) {
	if len(uids) == 0 {
		return nil, nil
	}
	var set imap.UIDSet
	set.AddNum(uids...)
	sections := []*imap.FetchItemBodySection{{Peek: true, Partial: &imap.SectionPartial{Offset: 0, Size: int64(bodyCap)}}}
	if !full {
		// A search reads the whole header and a prefix of the text, so a
		// message with headers longer than bodyCap still has its From,
		// Subject and Date.
		sections = []*imap.FetchItemBodySection{
			{Specifier: imap.PartSpecifierHeader, Peek: true},
			{Specifier: imap.PartSpecifierText, Peek: true, Partial: &imap.SectionPartial{Offset: 0, Size: int64(bodyCap)}},
		}
	}
	bufs, err := s.c.Fetch(set, &imap.FetchOptions{
		UID: true, Flags: true, InternalDate: true,
		BodyStructure: &imap.FetchItemBodyStructure{Extended: false},
		BodySection:   sections,
	}).Collect()
	if isStructureErr(err) {
		if err := s.reconnect(name); err != nil {
			return nil, err
		}
		// Retry one message at a time so only the one whose structure
		// fails is read whole.
		var out []provider.Message
		skipped := 0
		for _, u := range uids {
			var got []provider.Message
			var err error
			if len(uids) == 1 {
				got, err = s.fetchRawMessage(name, validity, u, full)
			} else {
				got, err = s.fetchMessages(name, validity, []imap.UID{u}, bodyCap, full, true)
			}
			if errors.Is(err, provider.ErrTooLarge) && !strict {
				skipped++
				continue
			}
			if err != nil {
				return nil, err
			}
			out = append(out, got...)
		}
		if skipped > 0 {
			log.Printf("smtpimap: %d of %d messages skipped: body structure unparseable and over the %d byte whole-message limit", skipped, len(uids), rawFallbackCap)
		}
		return out, nil
	}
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
		raw := joinSections(b.BodySection)
		parts := structureParts(b.BodyStructure)
		fromRaw, _ := rawParts(raw) // a truncated read still names its early parts
		parts = withHeaders(parts, fromRaw)
		if parts, err = s.fillHeaders(b.UID, b.BodyStructure, parts); err != nil {
			return nil, err
		}
		m, err := s.buildMessage(name, validity, fetched{uid: b.UID, flags: b.Flags, date: b.InternalDate, raw: raw}, parts, full)
		if err != nil {
			continue // an unparseable message is skipped, not fatal
		}
		out = append(out, m)
	}
	return out, nil
}

// joinSections rebuilds a message prefix from the sections of one FETCH: the
// whole message, or HEADER followed by a prefix of TEXT.
func joinSections(secs []imapclient.FetchBodySectionBuffer) []byte {
	if len(secs) == 1 {
		return secs[0].Bytes
	}
	var hdr, text []byte
	for _, sec := range secs {
		switch sec.Section.Specifier {
		case imap.PartSpecifierHeader:
			hdr = sec.Bytes
		case imap.PartSpecifierText:
			text = sec.Bytes
		}
	}
	return append(append([]byte{}, hdr...), text...)
}

// fillHeaders reads, with BODY.PEEK[<part>.MIME], the headers of the parts of
// a multipart/mixed message whose attachment status the basic structure
// leaves open: text/plain or text/html parts with no name and no header read
// yet (a search reads none; a bounded read may stop before a part). Their
// Content-Disposition decides whether they are attachments.
func (s *session) fillHeaders(uid imap.UID, bs imap.BodyStructure, parts []mimePart) ([]mimePart, error) {
	mp, ok := bs.(*imap.BodyStructureMultiPart)
	if !ok || !strings.EqualFold(mp.Subtype, "mixed") {
		return parts, nil
	}
	var secs []*imap.FetchItemBodySection
	for _, p := range parts {
		if !p.known && p.filename == "" && (p.mediaType == "text/plain" || p.mediaType == "text/html") {
			secs = append(secs, &imap.FetchItemBodySection{Part: p.path, Specifier: imap.PartSpecifierMIME, Peek: true})
		}
	}
	if len(secs) == 0 {
		return parts, nil
	}
	var set imap.UIDSet
	set.AddNum(uid)
	got, err := s.c.Fetch(set, &imap.FetchOptions{UID: true, BodySection: secs}).Collect()
	if err != nil {
		return nil, s.err(err)
	}
	var hdrs []mimePart
	for _, b := range got {
		for _, sec := range b.BodySection {
			hdrs = append(hdrs, partFromHeader(readMIMEHeader(sec.Bytes), sec.Section.Part, nil))
		}
	}
	return withHeaders(parts, hdrs), nil
}

// readMIMEHeader parses a BODY[<part>.MIME] response; a damaged header gives
// what was read before the damage.
func readMIMEHeader(b []byte) textproto.MIMEHeader {
	h, _ := textproto.NewReader(bufio.NewReader(bytes.NewReader(b))).ReadMIMEHeader()
	return h
}

// isStructureErr reports a failure to parse a BODY or BODYSTRUCTURE response.
// The imap library has no typed error for it, so this matches the grammar
// names its decoder wraps the failure in ("in body-type-mpart: ...").
func isStructureErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "body-type-") || strings.Contains(msg, "body-ext-") || strings.Contains(msg, "body-fld-")
}

// reconnect replaces a connection the client closed after a parse error and
// selects name read-only again.
func (s *session) reconnect(name string) error {
	_ = s.c.Close()
	s.release()
	s.release = func() {}
	ns, err := s.p.open(s.ctx)
	if err != nil {
		return err
	}
	s.c, s.release = ns.c, ns.release
	_, err = s.selectBox(name, true)
	return err
}

// fetched is what buildMessage needs from a FETCH.
type fetched struct {
	uid   imap.UID
	flags []imap.Flag
	date  time.Time
	raw   []byte
}

// fetchRaw reads one whole message with BODY.PEEK[] (never BODY[], so \Seen
// is left alone). It checks RFC822.SIZE against rawFallbackCap first, then
// asks for at most rawFallbackCap+1 bytes and reads no more than that from the
// literal, so a server that misreports the size cannot push more into memory.
func (s *session) fetchRaw(uid imap.UID) (fetched, error) {
	tooLarge := func(size string) error {
		return fmt.Errorf("%w: message is %s bytes, over the %d byte limit for reading it whole (its body structure could not be parsed)",
			provider.ErrTooLarge, size, rawFallbackCap)
	}
	var set imap.UIDSet
	set.AddNum(uid)
	info, err := s.c.Fetch(set, &imap.FetchOptions{UID: true, Flags: true, InternalDate: true, RFC822Size: true}).Collect()
	if err != nil {
		return fetched{}, s.err(err)
	}
	if len(info) == 0 {
		return fetched{}, fmt.Errorf("%w: uid %d", provider.ErrNotFound, uid)
	}
	if info[0].RFC822Size > rawFallbackCap {
		return fetched{}, tooLarge(fmt.Sprint(info[0].RFC822Size))
	}
	limit := rawFallbackCap + 1
	section := &imap.FetchItemBodySection{Peek: true, Partial: &imap.SectionPartial{Offset: 0, Size: limit}}
	cmd := s.c.Fetch(set, &imap.FetchOptions{UID: true, BodySection: []*imap.FetchItemBodySection{section}})
	var buf bytes.Buffer
	found := false
	for msg := cmd.Next(); msg != nil; msg = cmd.Next() {
		for item := msg.Next(); item != nil; item = msg.Next() {
			sec, ok := item.(imapclient.FetchItemDataBodySection)
			if !ok || sec.Literal == nil || found {
				continue
			}
			found = true
			buf.Grow(int(min(sec.Literal.Size(), limit)))
			if _, err := buf.ReadFrom(io.LimitReader(sec.Literal, limit)); err != nil {
				_ = cmd.Close()
				return fetched{}, s.err(err)
			}
		}
	}
	if err := cmd.Close(); err != nil {
		return fetched{}, s.err(err)
	}
	if !found {
		return fetched{}, fmt.Errorf("%w: uid %d", provider.ErrNotFound, uid)
	}
	if int64(buf.Len()) > rawFallbackCap {
		return fetched{}, tooLarge("more than " + fmt.Sprint(rawFallbackCap))
	}
	return fetched{uid: uid, flags: info[0].Flags, date: info[0].InternalDate, raw: buf.Bytes()}, nil
}

// fetchRawMessage is the fallback for a body structure the client cannot
// parse: the message is read whole and its parts come from net/mail and
// mime/multipart, numbered as the server numbers them. A message over
// rawFallbackCap fails with ErrTooLarge.
func (s *session) fetchRawMessage(name string, validity uint32, uid imap.UID, full bool) ([]provider.Message, error) {
	f, err := s.fetchRaw(uid)
	if errors.Is(err, provider.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	parts, _ := rawParts(f.raw)
	m, err := s.buildMessage(name, validity, f, parts, full)
	if err != nil {
		return nil, nil // an unparseable message is skipped, not fatal
	}
	return []provider.Message{m}, nil
}

func hasFlag(flags []imap.Flag, f imap.Flag) bool {
	for _, x := range flags {
		if strings.EqualFold(string(x), string(f)) {
			return true
		}
	}
	return false
}

func (s *session) buildMessage(name string, validity uint32, f fetched, parts []mimePart, full bool) (provider.Message, error) {
	hdr, err := mail.ReadMessage(bytes.NewReader(f.raw))
	if err != nil {
		return provider.Message{}, err
	}
	h := hdr.Header
	date, err := h.Date()
	if err != nil {
		date = f.date
	}
	from := parseAddresses(h, "From")
	var fromAddr provider.Address
	if len(from) > 0 {
		fromAddr = from[0]
	}
	atts := attachments(parts)
	m := provider.Message{
		ID:             messageID(name, validity, f.uid),
		ThreadID:       threadIDFromHeader(h),
		Mailboxes:      []string{s.neutral(name)},
		From:           fromAddr,
		To:             parseAddresses(h, "To"),
		Cc:             parseAddresses(h, "Cc"),
		Subject:        decodeHeader(h.Get("Subject")),
		Date:           date,
		RFCMessageID:   strings.TrimSpace(h.Get("Message-Id")),
		References:     strings.TrimSpace(h.Get("References")),
		Unread:         !hasFlag(f.flags, imap.FlagSeen),
		HasAttachments: len(atts) > 0,
	}
	text, html := bodies(f.raw)
	m.Snippet = snippet(text)
	if full {
		m.BodyText, m.BodyHTML = text, html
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
	msgs, err := s.fetchMessages(name, validity, []imap.UID{uid}, messageFetchCap, true, true)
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
		got, err := s.fetchMessages(name, sd.UIDValidity, uids, threadFetchCap, true, false)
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
	bufs, err := s.c.Fetch(set, &imap.FetchOptions{UID: true, BodyStructure: &imap.FetchItemBodyStructure{Extended: false}}).Collect()
	var sp *mimePart
	var body []byte
	switch {
	case isStructureErr(err):
		// The client dropped the connection; read the message whole and
		// find the part by the same path numbering.
		if err := s.reconnect(name); err != nil {
			return nil, provider.AttachmentMeta{}, err
		}
		f, err := s.fetchRaw(uid)
		if err != nil {
			return nil, provider.AttachmentMeta{}, err
		}
		parts, _ := rawParts(f.raw)
		if sp = findPart(parts, path); sp != nil {
			body = sp.body
		}
	case err != nil:
		return nil, provider.AttachmentMeta{}, s.err(err)
	case len(bufs) == 0:
		return nil, provider.AttachmentMeta{}, fmt.Errorf("%w: message %s", provider.ErrNotFound, messageID)
	default:
		sp = findPart(structureParts(bufs[0].BodyStructure), path)
		if sp == nil {
			break
		}
		if sp.size > provider.MaxAttachment {
			return nil, provider.AttachmentMeta{ID: attachmentID, Filename: sp.filename, MIMEType: sp.mediaType, Size: sp.size},
				fmt.Errorf("%w: %d bytes", provider.ErrTooLarge, sp.size)
		}
		// The basic structure has no Content-Disposition: read the part's
		// MIME header with its body.
		mimeHdr := &imap.FetchItemBodySection{Part: path, Specifier: imap.PartSpecifierMIME, Peek: true}
		part := &imap.FetchItemBodySection{Part: path, Peek: true}
		got, err := s.c.Fetch(set, &imap.FetchOptions{UID: true, BodySection: []*imap.FetchItemBodySection{mimeHdr, part}}).Collect()
		if err != nil {
			return nil, provider.AttachmentMeta{}, s.err(err)
		}
		if len(got) == 0 {
			return nil, provider.AttachmentMeta{}, fmt.Errorf("%w: attachment %q", provider.ErrNotFound, attachmentID)
		}
		for _, sec := range got[0].BodySection {
			if sec.Section.Specifier == imap.PartSpecifierMIME {
				*sp = withHeaders([]mimePart{*sp}, []mimePart{partFromHeader(readMIMEHeader(sec.Bytes), sp.path, nil)})[0]
			} else {
				body = sec.Bytes
			}
		}
	}
	if sp == nil || !isAttachment(*sp) || body == nil {
		return nil, provider.AttachmentMeta{}, fmt.Errorf("%w: attachment %q", provider.ErrNotFound, attachmentID)
	}
	meta := provider.AttachmentMeta{ID: attachmentID, Filename: sp.filename, MIMEType: sp.mediaType, Size: sp.size}
	data, err := io.ReadAll(io.LimitReader(decodePart(sp.encoding, body), provider.MaxAttachment+1))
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
