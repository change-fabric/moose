package sendflow

import (
	"context"
	"net/url"
	"strings"

	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/approver/selectlink"
)

// Selection statuses a bundle link reports for each requested id.
const (
	SelectionSelected   = "selected"
	SelectionUnknown    = "unknown"
	SelectionNotPending = "not_pending"
	SelectionForeign    = "foreign"
)

// BundleEntry is one requested id and whether the link would select it.
type BundleEntry struct {
	RequestID string `json:"request_id"`
	Selection string `json:"selection"`
}

// BundleOut is the bundle link and the status of every id behind it. URL is
// empty unless every id is selected.
type BundleOut struct {
	URL     string
	Entries []BundleEntry
	Bad     []string
}

// Bundle checks each id and, when all are selectable, builds the one-link
// queue URL. The link only pre-selects rows: what the passkey signs is the
// BulkDigest over the items the owner leaves selected.
func (s *Service) Bundle(ctx context.Context, owner string, ids []string) BundleOut {
	var out BundleOut
	base := ""
	seen := map[string]bool{}
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		st := SelectionSelected
		ap, err := s.Store.GetApproval(ctx, id)
		switch {
		case err != nil:
			st = SelectionUnknown
		case ap.Owner != owner:
			st = SelectionForeign
		default:
			if base == "" {
				base = queueBase(ap.ApprovalURL)
			}
			st = s.selectable(ctx, ap)
		}
		if st != SelectionSelected {
			out.Bad = append(out.Bad, id)
		}
		out.Entries = append(out.Entries, BundleEntry{RequestID: id, Selection: st})
	}
	if len(out.Entries) > 0 && len(out.Bad) == 0 && len(out.Entries) <= selectlink.Max && base != "" {
		sel := make([]string, len(out.Entries))
		for i, e := range out.Entries {
			sel[i] = e.RequestID
		}
		out.URL = base + "?select=" + url.QueryEscape(strings.Join(sel, ","))
	}
	return out
}

func (s *Service) selectable(ctx context.Context, ap store.Approval) string {
	if ap.Kind != store.KindEmailSend || ap.Status != store.ApprovalPending || !s.now().Before(ap.Expires) {
		return SelectionNotPending
	}
	if st, err := s.Approver.Status(ctx, ap.ID); err == nil && st.Status != "pending" {
		return SelectionNotPending
	}
	return SelectionSelected
}

// queueBase turns an approval URL (.../approve/r/<id>) into the queue URL.
func queueBase(approvalURL string) string {
	i := strings.Index(approvalURL, "/approve/r/")
	if i < 0 {
		return ""
	}
	return approvalURL[:i] + "/approve/queue"
}
