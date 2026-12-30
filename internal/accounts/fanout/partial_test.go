package fanout_test

import (
	"context"
	"testing"

	"github.com/change-fabric/moose/internal/accounts/fanout"
	"github.com/change-fabric/moose/internal/accounts/store"
)

// An account that stops for want of time but returns hits is reported as
// partial with reason search_timed_out, not as a timeout, and keeps its place.
func TestRunReportsPartialAccountAsStillIndexing(t *testing.T) {
	accts := []store.Account{{ID: "acc_a", Address: "a@x.com", Status: store.StatusOK}}
	results, reports, keep := fanout.Run(context.Background(), fanout.Limits{}, accts,
		func(context.Context, store.Account) (fanout.PerAccountResult[int], error) {
			return fanout.PerAccountResult[int]{Next: "c", Partial: true}, nil
		})
	r := reports[0]
	if r.Status != fanout.StatusPartial || r.Reason != "search_timed_out" || !r.HasMore || !keep["acc_a"] || results["acc_a"].Next != "c" {
		t.Fatalf("report %+v keep %v results %+v", r, keep, results)
	}
}

// Items not read in full make an account partial for that reason, which says
// nothing about time and leaves its cursor alone. Running out of time wins.
func TestRunReportsIncompleteItems(t *testing.T) {
	for _, tc := range []struct {
		res    fanout.PerAccountResult[int]
		reason string
	}{
		{fanout.PerAccountResult[int]{Incomplete: 3}, "not_fully_read"},
		{fanout.PerAccountResult[int]{Incomplete: 3, Next: "c"}, "not_fully_read"},
		{fanout.PerAccountResult[int]{Incomplete: 3, Next: "c", Partial: true}, "search_timed_out"},
	} {
		results, reports, _ := fanout.Run(context.Background(), fanout.Limits{}, []store.Account{{ID: "acc_a", Status: store.StatusOK}},
			func(context.Context, store.Account) (fanout.PerAccountResult[int], error) { return tc.res, nil })
		r := reports[0]
		if r.Status != fanout.StatusPartial || r.Reason != tc.reason || r.Incomplete != 3 || r.HasMore != (tc.res.Next != "") || results["acc_a"].Next != tc.res.Next {
			t.Errorf("%+v reported as %+v", tc.res, r)
		}
	}
}

// A partial account with no cursor cannot be resumed: it reports no_progress,
// no more pages, and keeps no place.
func TestRunPartialWithoutCursorEndsTheAccount(t *testing.T) {
	accts := []store.Account{{ID: "acc_a", Address: "a@x.com", Status: store.StatusOK}}
	_, reports, keep := fanout.Run(context.Background(), fanout.Limits{}, accts,
		func(context.Context, store.Account) (fanout.PerAccountResult[int], error) {
			return fanout.PerAccountResult[int]{Partial: true}, nil
		})
	r := reports[0]
	if r.Status != fanout.StatusPartial || r.Reason != "no_progress" || r.HasMore || keep["acc_a"] {
		t.Fatalf("report %+v keep %v", r, keep)
	}
}
