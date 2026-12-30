package smtpimap

import (
	"bytes"
	"errors"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-message"

	"github.com/change-fabric/moose/internal/email/provider"
	"github.com/change-fabric/moose/internal/htmltext"
)

// Matching a search here instead of on the server. Proton Bridge's SEARCH
// loads data for every message in the mailbox before it looks at the UID key:
// the whole message for a header or text key, the date from its database for
// SINCE and BEFORE. A smaller UID range therefore costs the same, and a header
// or text SEARCH never finishes on a large mailbox (#252). Its FETCH loads
// only the messages named, and answers envelopes from the database.

const (
	// messageWindow is the first step of a search that reads messages.
	messageWindow imap.UID = 50
	// maxLocalWindow bounds the envelopes one step holds in memory.
	maxLocalWindow imap.UID = 8192
	// textPrefix is how much of a message a text search reads first, and
	// textLimit how much when its text runs past that.
	textPrefix = 64 << 10
	textLimit  = 1 << 20
	// maxSetRanges is the most ranges a FETCH names before it asks for the
	// span that holds them instead, to keep the command line short.
	maxSetRanges = 200
)

// filtersInMessage reports whether q needs more than dates and flags.
func filtersInMessage(q provider.Query) bool {
	return q.From != "" || q.To != "" || q.Subject != "" || q.Text != "" || q.HasAttachment
}

// dated reports whether q has a filter Bridge's SEARCH answers without reading
// messages, so one SEARCH over the whole mailbox can narrow the UIDs.
func dated(q provider.Query) bool {
	return !q.After.IsZero() || !q.Before.IsZero() || q.Unread
}

// readsMessages reports whether matching q makes Bridge load messages, not
// just envelopes. Even one header field does.
func readsMessages(q provider.Query) bool { return q.Text != "" || q.HasAttachment }

// localStep is a searchStep that matches q here. among, when not nil, holds
// the only UIDs worth reading, ascending. incomplete is told how many messages
// a finished step passed over without reading all their text.
func (s *session) localStep(q provider.Query, among []imap.UID, incomplete func(int)) searchStep {
	return func(crit *imap.SearchCriteria, until time.Time) ([]imap.UID, bool, error) {
		set := crit.UID[0]
		if among != nil {
			var in []imap.UID
			for _, u := range among {
				if set.Contains(u) {
					in = append(in, u)
				}
			}
			if len(in) == 0 || !filtersInMessage(q) {
				return in, false, nil
			}
			var narrow imap.UIDSet
			narrow.AddNum(in...)
			if len(narrow) > maxSetRanges {
				narrow = imap.UIDSet{{Start: in[0], Stop: in[len(in)-1]}}
			}
			set = narrow
		}
		short := 0
		hits, timedOut, err := s.within(until, func() (hits []imap.UID, err error) {
			hits, short, err = s.matchLocally(q, set)
			return hits, err
		})
		if err == nil && !timedOut {
			incomplete(short)
		}
		return hits, timedOut, err
	}
}

// matchLocally returns the UIDs of set that match q, and how many others may
// match because not all their text was read. It reads messages only when the
// envelope leaves the match open.
func (s *session) matchLocally(q provider.Query, set imap.UIDSet) (hits []imap.UID, incomplete int, err error) {
	msgs, err := s.c.Fetch(set, &imap.FetchOptions{UID: true, Envelope: true, InternalDate: true, Flags: true}).Collect()
	if err != nil {
		return nil, 0, err
	}
	want := foldSpace(q.Text)
	var pass, open []imap.UID
	inEnvelope := map[imap.UID]bool{}
	for _, m := range msgs {
		if m.Envelope == nil {
			continue
		}
		// SINCE and BEFORE compare calendar days, as the server would.
		day := calendarDay(m.InternalDate)
		e := m.Envelope
		switch {
		case !q.After.IsZero() && day.Before(calendarDay(q.After)),
			!q.Before.IsZero() && !day.Before(calendarDay(q.Before)),
			q.Unread && hasFlag(m.Flags, imap.FlagSeen),
			!containsFold(e.Subject, q.Subject),
			!addressMatches(e.From, q.From),
			!addressMatches(e.To, q.To):
			continue
		}
		pass = append(pass, m.UID)
		inEnvelope[m.UID] = strings.Contains(foldSpace(e.Subject), want) ||
			addressMatches(e.From, q.Text) || addressMatches(e.To, q.Text) || addressMatches(e.Cc, q.Text)
	}
	if q.HasAttachment && len(pass) > 0 {
		if pass, err = s.withAttachment(pass); err != nil {
			return nil, 0, err
		}
	}
	for _, u := range pass {
		if inEnvelope[u] {
			hits = append(hits, u)
		} else {
			open = append(open, u)
		}
	}
	found, cut, undecoded, err := s.matchText(open, want, textPrefix, 25)
	if err != nil {
		return nil, 0, err
	}
	hits = append(hits, found...)
	found, cut, bad, err := s.matchText(cut, want, textLimit, 4)
	return append(hits, found...), len(cut) + undecoded + bad, err
}

// withAttachment keeps the uids whose Content-Type says they may carry one.
func (s *session) withAttachment(uids []imap.UID) (out []imap.UID, err error) {
	msgs, err := s.c.Fetch(imap.UIDSetNum(uids...), &imap.FetchOptions{UID: true, BodySection: []*imap.FetchItemBodySection{
		{Specifier: imap.PartSpecifierHeader, HeaderFields: []string{"Content-Type"}, Peek: true},
	}}).Collect()
	for _, m := range msgs {
		if containsFold(string(joinSections(m.BodySection)), "multipart/mixed") {
			out = append(out, m.UID)
		}
	}
	return out, err
}

// matchText reads up to size bytes of each message, batch at a time. It
// returns those whose text holds want, those of the others that go on past
// size, and how many read whole have text it could not decode.
func (s *session) matchText(uids []imap.UID, want string, size int64, batch int) (hits, cut []imap.UID, bad int, err error) {
	for part := range slices.Chunk(uids, batch) {
		msgs, err := s.c.Fetch(imap.UIDSetNum(part...), &imap.FetchOptions{UID: true, BodySection: []*imap.FetchItemBodySection{
			{Peek: true, Partial: &imap.SectionPartial{Offset: 0, Size: size}},
		}}).Collect()
		if err != nil {
			return nil, nil, 0, err
		}
		for _, m := range msgs {
			raw := joinSections(m.BodySection)
			text, whole := searchableText(raw)
			switch {
			case strings.Contains(foldSpace(text), want):
				hits = append(hits, m.UID)
			case int64(len(raw)) >= size:
				cut = append(cut, m.UID)
			case !whole:
				bad++
			}
		}
	}
	return hits, cut, bad, nil
}

// searchableText is the headers and the decoded text of every text part of raw,
// forwarded messages included, and the attachment names. whole is false when some of it
// could not be read, as when raw is cut short.
func searchableText(raw []byte) (text string, whole bool) {
	var b strings.Builder
	whole = writeText(&b, raw, 0)
	return b.String(), whole
}

func writeText(b *strings.Builder, raw []byte, depth int) (whole bool) {
	e, err := message.Read(bytes.NewReader(raw))
	if e == nil || (err != nil && !message.IsUnknownCharset(err) && !message.IsUnknownEncoding(err)) {
		b.Write(raw)
		return false
	}
	// TEXT covers the headers too, such as Reply-To or Message-ID.
	header, _, _ := bytes.Cut(raw, []byte("\r\n\r\n"))
	b.WriteString(decodeHeader(string(header)) + "\n")
	whole = err == nil // Walk does not repeat an error of the message itself
	err = e.Walk(func(path []int, p *message.Entity, err error) error {
		if err != nil {
			if !message.IsUnknownCharset(err) && !message.IsUnknownEncoding(err) {
				return err
			}
			whole = false
		}
		if depth+len(path) > maxMIMEDepth {
			return errors.New("smtpimap: mime nesting too deep")
		}
		mt, params, _ := p.Header.ContentType()
		_, disp, _ := p.Header.ContentDisposition()
		b.WriteString(decodeHeader(params["name"]) + "\n" + decodeHeader(disp["filename"]) + "\n")
		if !strings.HasPrefix(mt, "text/") && mt != "message/rfc822" {
			return nil
		}
		body, err := io.ReadAll(p.Body) // a cut part still yields its start
		whole = whole && err == nil
		switch mt {
		case "text/html":
			b.WriteString(htmltext.Convert(string(body)))
		case "message/rfc822":
			whole = writeText(b, body, depth+len(path)+1) && whole
		default:
			b.Write(body)
		}
		b.WriteByte('\n')
		return nil
	})
	return whole && err == nil
}

func calendarDay(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

func containsFold(s, sub string) bool {
	return strings.Contains(strings.ToLower(s), strings.ToLower(sub))
}

// foldSpace lower-cases s and makes every run of white space one space, so a
// phrase matches across a line break.
func foldSpace(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

// addressMatches reports whether any of list, as "name <address>", holds want.
func addressMatches(list []imap.Address, want string) bool {
	if want == "" {
		return true
	}
	for _, a := range list {
		if containsFold(a.Name+" <"+a.Addr()+">", want) {
			return true
		}
	}
	return false
}
