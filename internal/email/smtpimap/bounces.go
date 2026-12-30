package smtpimap

import (
	"context"
	"sort"
	"time"

	"github.com/emersion/go-imap/v2"

	"github.com/change-fabric/moose/internal/email/bounce"
)

// maxBounceNotices caps how many delivery-failure notices one lookup reads.
const maxBounceNotices = 50

var _ bounce.Finder = (*Provider)(nil)

// FindBounces looks in INBOX for delivery-failure notices since a time and
// returns a verdict for each of messageIDs that a notice proves bounced or
// delayed. The search is IMAP SEARCH on FROM mailer-daemon or postmaster plus
// SINCE; each hit is read whole with BODY.PEEK[] (so \Seen is untouched) and
// judged by bounce.Evaluate. It is read-only and keeps nothing. SINCE has day
// precision, so the notice's own Date is what bounce.Evaluate checks.
func (p *Provider) FindBounces(ctx context.Context, since time.Time, messageIDs []string) ([]bounce.Outcome, error) {
	if len(messageIDs) == 0 {
		return nil, nil
	}
	s, err := p.open(ctx)
	if err != nil {
		return nil, err
	}
	defer s.close()
	if err := s.load(); err != nil {
		return nil, err
	}
	name, err := s.resolve("INBOX")
	if err != nil {
		return nil, err
	}
	sd, err := s.selectBox(name, true)
	if err != nil {
		return nil, err
	}
	if sd.UIDNext <= 1 {
		return nil, nil
	}
	from := func(v string) imap.SearchCriteria {
		return imap.SearchCriteria{Header: []imap.SearchCriteriaHeaderField{{Key: "From", Value: v}}}
	}
	crit := imap.SearchCriteria{
		Since: since,
		Or:    [][2]imap.SearchCriteria{{from("mailer-daemon"), from("postmaster")}},
	}
	var until time.Time
	if dl, ok := ctx.Deadline(); ok {
		until = dl.Add(-searchReserve)
	}
	sr, err := s.searchNewest(name, crit, stagePlan{top: sd.UIDNext - 1, floor: 1, minWindow: minSearchWindow}, maxBounceNotices, until, s.waitSearch)
	if err != nil {
		return nil, err
	}
	uids := sr.uids
	sort.Slice(uids, func(i, j int) bool { return uids[i] > uids[j] })
	if len(uids) > maxBounceNotices {
		uids = uids[:maxBounceNotices]
	}
	best := map[string]bounce.Outcome{}
	var order []string
	for _, uid := range uids {
		f, err := s.fetchRaw(uid)
		if err != nil {
			continue // one unreadable notice does not hide the others
		}
		for _, id := range messageIDs {
			if best[id].State == bounce.StateBounced {
				continue
			}
			// A permanent failure supersedes a delay notice for the same id.
			if o := bounce.Evaluate(f.raw, id, since); o.State != bounce.StateNone {
				if _, seen := best[id]; !seen {
					order = append(order, id)
				}
				best[id] = o
			}
		}
	}
	var out []bounce.Outcome
	for _, id := range order {
		out = append(out, best[id])
	}
	return out, nil
}
