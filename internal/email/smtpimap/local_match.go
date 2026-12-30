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
	// textWindow is the first step of a text search, which reads messages.
	textWindow imap.UID = 50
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

// localStep is a searchStep that matches q here. among, when not nil, holds
// the only UIDs worth reading, ascending: those the server matched on dates
// and flags.
func (s *session) localStep(q provider.Query, among []imap.UID) searchStep {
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
		return s.within(until, func() ([]imap.UID, error) { return s.matchLocally(q, set) })
	}
}

// matchLocally returns the UIDs of set that match q, reading envelopes and,
// for a text search, the text of the messages the envelope leaves open.
func (s *session) matchLocally(q provider.Query, set imap.UIDSet) (hits []imap.UID, err error) {
	opts := &imap.FetchOptions{UID: true, Envelope: true, InternalDate: true, Flags: true}
	if q.HasAttachment {
		opts.BodySection = []*imap.FetchItemBodySection{{
			Specifier: imap.PartSpecifierHeader, HeaderFields: []string{"Content-Type"}, Peek: true,
		}}
	}
	msgs, err := s.c.Fetch(set, opts).Collect()
	if err != nil {
		return nil, err
	}
	want := foldSpace(q.Text)
	var open []imap.UID
	for _, m := range msgs {
		if m.Envelope == nil {
			continue
		}
		// SINCE and BEFORE compare calendar days, as the server would.
		day := calendarDay(m.InternalDate)
		switch e := m.Envelope; {
		case !q.After.IsZero() && day.Before(calendarDay(q.After)),
			!q.Before.IsZero() && !day.Before(calendarDay(q.Before)),
			q.Unread && hasFlag(m.Flags, imap.FlagSeen),
			!containsFold(e.Subject, q.Subject),
			!addressMatches(e.From, q.From),
			!addressMatches(e.To, q.To),
			q.HasAttachment && !containsFold(string(joinSections(m.BodySection)), "multipart/mixed"):
			continue
		case want == "", strings.Contains(foldSpace(e.Subject), want),
			addressMatches(e.From, q.Text), addressMatches(e.To, q.Text), addressMatches(e.Cc, q.Text):
			hits = append(hits, m.UID)
		default:
			open = append(open, m.UID)
		}
	}
	found, cut, err := s.matchText(open, want, textPrefix, 25)
	if err != nil {
		return nil, err
	}
	hits = append(hits, found...)
	found, _, err = s.matchText(cut, want, textLimit, 4)
	return append(hits, found...), err
}

// matchText reads up to size bytes of each message, batch at a time, and
// returns those whose text holds want, and the others whose text went on past
// size.
func (s *session) matchText(uids []imap.UID, want string, size int64, batch int) (hits, cut []imap.UID, err error) {
	for part := range slices.Chunk(uids, batch) {
		msgs, err := s.c.Fetch(imap.UIDSetNum(part...), &imap.FetchOptions{UID: true, BodySection: []*imap.FetchItemBodySection{
			{Peek: true, Partial: &imap.SectionPartial{Offset: 0, Size: size}},
		}}).Collect()
		if err != nil {
			return nil, nil, err
		}
		for _, m := range msgs {
			raw := joinSections(m.BodySection)
			switch {
			case strings.Contains(foldSpace(searchableText(raw)), want):
				hits = append(hits, m.UID)
			case int64(len(raw)) >= size && endsInText(raw):
				cut = append(cut, m.UID)
			}
		}
	}
	return hits, cut, nil
}

// searchableText is the decoded text of every text part of raw, and the
// attachment names. raw may be cut short.
func searchableText(raw []byte) string {
	e, err := message.Read(bytes.NewReader(raw))
	if e == nil || (err != nil && !message.IsUnknownCharset(err) && !message.IsUnknownEncoding(err)) {
		return string(raw)
	}
	var b strings.Builder
	_ = e.Walk(func(path []int, p *message.Entity, err error) error {
		if err != nil && !message.IsUnknownCharset(err) && !message.IsUnknownEncoding(err) {
			return err
		}
		if len(path) > maxMIMEDepth {
			return errors.New("smtpimap: mime nesting too deep")
		}
		mt, params, _ := p.Header.ContentType()
		_, disp, _ := p.Header.ContentDisposition()
		b.WriteString(decodeHeader(params["name"]) + "\n" + decodeHeader(disp["filename"]) + "\n")
		if strings.HasPrefix(mt, "text/") || mt == "message/rfc822" {
			body, _ := io.ReadAll(p.Body) // a cut part still yields its start
			if mt == "text/html" {
				b.WriteString(htmltext.Convert(string(body)))
			} else {
				b.Write(body)
			}
			b.WriteByte('\n')
		}
		return nil
	})
	return b.String()
}

// endsInText reports whether raw, a message cut short, stops inside a text
// part, or before any part. A cut attachment is not worth reading on for.
func endsInText(raw []byte) bool {
	parts, _ := rawParts(raw)
	if len(parts) == 0 {
		return true
	}
	mt := parts[len(parts)-1].mediaType
	return mt == "" || strings.HasPrefix(mt, "text/") || strings.HasPrefix(mt, "message/")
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
