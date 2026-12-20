package graph

import (
	"context"
	"time"

	"github.com/change-fabric/moose/internal/email/bounce"
	"github.com/change-fabric/moose/internal/email/provider"
)

// maxBounceNotices caps how many delivery-failure notices one lookup reads.
const maxBounceNotices = 50

// maxBouncePages caps how many pages one candidate search follows. A page can
// come back thin because the search matches whole days and the client drops
// hits outside the exact window, so the next page may still hold a notice.
const maxBouncePages = 3

var _ bounce.Finder = (*Client)(nil)

// FindBounces looks in the Inbox for delivery-failure notices received since a
// time and returns a verdict for each of messageIDs (the sent messages'
// internetMessageId values) that a notice proves bounced or delayed. Three
// read-only searches find candidates: subject "Undeliverable" (an Exchange
// NDR), and sender postmaster or mailer-daemon. Each candidate is read whole
// with /$value and judged by bounce.Evaluate, which also requires the notice's
// Date to be after the send. Nothing is written or kept.
//
// The live behavior is UNVERIFIED (spike row "bounce-ndr" in
// docs/microsoft-graph-spike.md).
func (c *Client) FindBounces(ctx context.Context, since time.Time, messageIDs []string) ([]bounce.Outcome, error) {
	if len(messageIDs) == 0 {
		return nil, nil
	}
	var ids []string
	seen := map[string]bool{}
	for _, q := range []provider.Query{
		{Subject: "Undeliverable"},
		{From: "postmaster"},
		{From: "mailer-daemon"},
	} {
		// Search from SendSkew early: an immediate NDR can carry a Date just
		// before the ledger's send time, and Evaluate applies the allowance.
		q.Mailbox, q.After, q.Limit = provider.MailboxInbox, since.Add(-bounce.SendSkew), maxBounceNotices
		for page := 0; page < maxBouncePages && len(ids) < maxBounceNotices; page++ {
			res, err := c.Search(ctx, q)
			if err != nil {
				return nil, err
			}
			for _, m := range res.Messages {
				if !seen[m.ID] && len(ids) < maxBounceNotices {
					seen[m.ID] = true
					ids = append(ids, m.ID)
				}
			}
			if res.NextCursor == "" {
				break
			}
			q.Cursor = res.NextCursor
		}
	}
	best := map[string]bounce.Outcome{}
	var order []string
	for _, nid := range ids {
		raw, err := c.rawMessage(ctx, nid, bounce.MaxNotice)
		if err != nil {
			continue // one unreadable notice does not hide the others
		}
		for _, id := range messageIDs {
			if best[id].State == bounce.StateBounced {
				continue
			}
			// A permanent failure supersedes a delay notice for the same id.
			if o := bounce.Evaluate(raw, id, since); o.State != bounce.StateNone {
				if _, ok := best[id]; !ok {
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
