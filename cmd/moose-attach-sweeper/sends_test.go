package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/accounts/store/sqlite"
)

// With less than the reserve left before the Lambda's deadline, the send step
// starts nothing and leaves its rows pending, so the outbox step still runs.
func TestTheLambdaSendSweeperDefersRowsNearTheDeadline(t *testing.T) {
	ctx := context.Background()
	st, err := sqlite.OpenStore(ctx, filepath.Join(t.TempDir(), "e.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sent := time.Now().UTC().Add(-time.Hour)
	if err := st.ClaimSend(ctx, store.SendRow{RequestID: "r1", Owner: "owner", AccountID: "acc_1", Created: sent}, 9); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AdvanceSend(ctx, "r1", store.SendClaimed, store.SendSent, "m1", sent); err != nil {
		t.Fatal(err)
	}
	dctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	rep, err := newSendSweeper(st, quiet()).SweepSends(dctx)
	if err != nil || rep.Deferred != 1 || rep.Examined != 0 {
		t.Fatalf("report = %+v %v, want the row deferred", rep, err)
	}
	if row, _ := st.GetSend(ctx, "r1"); !row.PostSendPending {
		t.Fatalf("row = %+v, want it still pending", row)
	}
}

func TestNoTableBuildsNoSendSweeper(t *testing.T) {
	t.Setenv("MOOSE_DYNAMO_TABLE", "")
	sw, err := openSendSweeper(context.Background(), quiet(), loadDefaultAWS)
	if err != nil || sw != nil {
		t.Fatalf("sweeper = %v, %v, want none", sw, err)
	}
}

// The sweeper the Lambda builds runs post-send work over the table alone: a
// sent row past the grace whose approval is gone is settled (abandoned) and
// leaves the index, and a staged native row is skipped, not an error, since
// this sweeper has no provider.
func TestTheLambdaSendSweeperSettlesPostSendWorkWithoutProviders(t *testing.T) {
	ctx := context.Background()
	st, err := sqlite.OpenStore(ctx, filepath.Join(t.TempDir(), "e.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Now().UTC()
	acct := store.Account{Owner: "owner", ID: "acc_1", Provider: store.ProviderGoogle, ProviderUID: "me@x.org", Address: "me@x.org",
		Nickname: "me", Status: store.StatusOK, Created: now, Updated: now}
	if err := st.CreateAccount(ctx, acct); err != nil {
		t.Fatal(err)
	}
	sent := now.Add(-time.Hour)
	if err := st.ClaimSend(ctx, store.SendRow{RequestID: "r-sent", Owner: "owner", AccountID: "acc_1", Created: sent}, 9); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AdvanceSend(ctx, "r-sent", store.SendClaimed, store.SendSent, "m1", sent); err != nil {
		t.Fatal(err)
	}
	if err := st.ClaimSend(ctx, store.SendRow{RequestID: "r-staged", Owner: "owner", AccountID: "acc_1", Created: now}, 9); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PatchSend(ctx, "r-staged", store.SendClaimed, store.SendClaimed, store.SendPatch{StagingID: "s1"}, now); err != nil {
		t.Fatal(err)
	}
	rep, err := newSendSweeper(st, quiet()).SweepSends(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Abandoned != 1 || rep.Skipped != 1 || rep.Errors != 0 {
		t.Fatalf("report = %+v, want one abandoned and one skipped", rep)
	}
	if row, _ := st.GetSend(ctx, "r-sent"); row.PostSendPending {
		t.Fatalf("row = %+v, want its post-send work settled", row)
	}
}
