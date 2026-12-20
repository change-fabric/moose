package gmail

import (
	"context"
	"strconv"
	"time"

	"github.com/change-fabric/moose/internal/email/bounce"
)

const (
	maxBounceNotices = 50
	// maxBouncePages caps how many pages of notices one lookup follows.
	maxBouncePages = 6
	day            = 24 * time.Hour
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
	best := map[string]bounce.Outcome{}
	var order []string
	q := bounceQuery(since, time.Now())
	token := ""
	for page := 0; page < maxBouncePages; page++ {
		call := c.svc.Users.Messages.List(userMe).Q(q).MaxResults(maxBounceNotices).Context(ctx)
		if token != "" {
			call = call.PageToken(token)
		}
		res, err := call.Do()
		if err != nil {
			return nil, mapErr(err)
		}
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
				if best[id].State == bounce.StateBounced {
					continue
				}
				// A permanent failure supersedes a delay notice for the same id.
				if o := bounce.Evaluate(raw, id, since); o.State != bounce.StateNone {
					if _, seen := best[id]; !seen {
						order = append(order, id)
					}
					best[id] = o
				}
			}
			// Stop as soon as every id is proven bounced, so a later unrelated
			// read failure cannot erase a completed lookup.
			if allBounced(best, messageIDs) {
				return collect(best, order), nil
			}
		}
		token = res.NextPageToken
		if token == "" {
			break
		}
	}
	return collect(best, order), nil
}

func allBounced(best map[string]bounce.Outcome, ids []string) bool {
	for _, id := range ids {
		if best[id].State != bounce.StateBounced {
			return false
		}
	}
	return true
}

func collect(best map[string]bounce.Outcome, order []string) []bounce.Outcome {
	var out []bounce.Outcome
	for _, id := range order {
		out = append(out, best[id])
	}
	return out
}
