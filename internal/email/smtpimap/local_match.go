package smtpimap

import (
	"strings"
	"time"

	"github.com/emersion/go-imap/v2"

	"github.com/change-fabric/moose/internal/email/provider"
)

// matchHeaders is a search stage that reads the envelopes of set and matches q
// here. Proton Bridge answers an envelope fetch from its database but reads
// every message for a SEARCH on From or Subject, too slowly to finish (#252).
// Like waitSearch it abandons the connection at until.
func (s *session) matchHeaders(q provider.Query, set []imap.UIDSet, until time.Time) (uids []imap.UID, timedOut bool, err error) {
	cmd := s.c.Fetch(set[0], &imap.FetchOptions{UID: true, Envelope: true, InternalDate: true, Flags: true})
	type waited struct {
		uids []imap.UID
		err  error
	}
	ch := make(chan waited, 1)
	go func() {
		msgs, e := cmd.Collect()
		var hit []imap.UID
		for _, m := range msgs {
			if m.Envelope == nil {
				continue
			}
			// SINCE and BEFORE compare calendar days, as the server would.
			day := calendarDay(m.InternalDate)
			switch {
			case !q.After.IsZero() && day.Before(calendarDay(q.After)),
				!q.Before.IsZero() && !day.Before(calendarDay(q.Before)),
				q.Unread && hasFlag(m.Flags, imap.FlagSeen),
				!containsFold(m.Envelope.Subject, q.Subject),
				!addressMatches(m.Envelope.From, q.From),
				!addressMatches(m.Envelope.To, q.To):
				continue
			}
			hit = append(hit, m.UID)
		}
		ch <- waited{hit, e}
	}()
	var timeout <-chan time.Time
	if !until.IsZero() {
		t := time.NewTimer(time.Until(until))
		defer t.Stop()
		timeout = t.C
	}
	select {
	case r := <-ch:
		if r.err != nil {
			return nil, false, s.err(r.err)
		}
		return r.uids, false, nil
	case <-timeout:
		_ = s.c.Close()
		<-ch
		return nil, true, nil
	}
}

func calendarDay(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

func containsFold(s, sub string) bool {
	return strings.Contains(strings.ToLower(s), strings.ToLower(sub))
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
