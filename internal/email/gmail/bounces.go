package gmail

import (
	"context"
	"strconv"
	"time"

	"github.com/change-fabric/moose/internal/email/bounce"
)

const (
	maxBounceNotices = 50
	day              = 24 * time.Hour
)

var _ bounce.Finder = (*Client)(nil)

// bounceQuery is the search for delivery-failure notices since a time. Gmail's
// newer_than takes whole days, so the window rounds up; the notice's own Date
// is checked against since by bounce.Evaluate.
func bounceQuery(since, now time.Time) string {
	days := int((now.Sub(since) + day - 1) / day)
	if days < 1 {
		days = 1
	}
	return "from:(mailer-daemon OR postmaster) newer_than:" + strconv.Itoa(days) + "d"
}

// FindBounces searches for delivery-failure notices newer than since and
// returns a verdict for each of messageIDs that a notice proves bounced or
// delayed. It is read-only: one list and one raw get per notice, under the
// scopes the account already holds. Nothing is kept.
func (c *Client) FindBounces(ctx context.Context, since time.Time, messageIDs []string) ([]bounce.Outcome, error) {
	if len(messageIDs) == 0 {
		return nil, nil
	}
	res, err := c.svc.Users.Messages.List(userMe).Q(bounceQuery(since, time.Now())).
		MaxResults(maxBounceNotices).Context(ctx).Do()
	if err != nil {
		return nil, mapErr(err)
	}
	var out []bounce.Outcome
	done := map[string]bool{}
	for _, ref := range res.Messages {
		m, err := c.svc.Users.Messages.Get(userMe, ref.Id).Format("raw").Context(ctx).Do()
		if err != nil {
			return nil, mapErr(err)
		}
		raw, err := decode(m.Raw)
		if err != nil {
			continue
		}
		for _, id := range messageIDs {
			if done[id] {
				continue
			}
			if o := bounce.Evaluate(raw, id, since); o.State != bounce.StateNone {
				done[id] = true
				out = append(out, o)
			}
		}
	}
	return out, nil
}
