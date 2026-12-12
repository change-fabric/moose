package store_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/accounts/store/sqlite"
)

// blockBeforeWrite blocks a contact just before the first contact batch is
// written, as an owner acting between the batch's read and its write would.
type blockBeforeWrite struct {
	store.Backend
	block func()
}

func (b *blockBeforeWrite) Transact(ctx context.Context, ops []store.Op) error {
	if b.block != nil && len(ops) > 0 && strings.HasPrefix(ops[0].Item.PK, "CBATCH#") {
		f := b.block
		b.block = nil
		f()
	}
	return b.Backend.Transact(ctx, ops)
}

// faultLast makes the last write of the first contact batch fail its
// condition, then checks that none of the batch's earlier writes landed.
type faultLast struct {
	store.Backend
	fault   func()
	checked func()
}

func (b *faultLast) Transact(ctx context.Context, ops []store.Op) error {
	if b.fault == nil || len(ops) == 0 || !strings.HasPrefix(ops[0].Item.PK, "CBATCH#") {
		return b.Backend.Transact(ctx, ops)
	}
	f := b.fault
	b.fault = nil
	f()
	err := b.Backend.Transact(ctx, ops)
	b.checked()
	return err
}

func TestContactBatchRollsBackEveryWriteOnAFaultInsideTheTransaction(t *testing.T) {
	ctx := context.Background()
	be, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "e.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer be.Close()
	direct := store.New(be)
	hook := &faultLast{Backend: be}
	rolledBack := false
	// The known mark is the last write; a contact created for it after the
	// batch read fails that write inside the transaction.
	hook.fault = func() {
		if err := direct.PutContact(ctx, store.Contact{AccountID: "acc_1", Address: "z-late@x.com", Trust: store.TrustBlocked}); err != nil {
			t.Fatal(err)
		}
	}
	hook.checked = func() {
		for _, a := range []string{"a@x.com", "b@x.com"} {
			if _, err := direct.GetContact(ctx, "acc_1", a); err == nil {
				t.Fatalf("%s was written by an aborted batch", a)
			}
		}
		if _, err := direct.GetContactBatch(ctx, "send1"); err == nil {
			t.Fatal("the claim of an aborted batch was written")
		}
		rolledBack = true
	}
	row, err := store.New(hook).ApplyContactBatch(ctx, store.ContactBatchRow{RequestID: "send1", Owner: "owner", AccountID: "acc_1", Known: []string{"z-late@x.com"}}, []string{"a@x.com", "b@x.com"})
	if err != nil {
		t.Fatal(err)
	}
	if !rolledBack {
		t.Fatal("the fault was never injected")
	}
	// The retry re-reads the late contact and leaves it as the owner set it.
	if len(row.Applied) != 2 || len(row.Known) != 0 {
		t.Fatalf("row = %+v", row)
	}
	if c, _ := direct.GetContact(ctx, "acc_1", "z-late@x.com"); c.Trust != store.TrustBlocked {
		t.Fatalf("late contact = %+v", c)
	}
}

func TestContactBatchKeepsABlockSetBetweenItsReadAndWrite(t *testing.T) {
	ctx := context.Background()
	be, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "e.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer be.Close()
	direct := store.New(be)
	if err := direct.PutContact(ctx, store.Contact{AccountID: "acc_1", Address: "race@x.com", Trust: store.TrustKnown}); err != nil {
		t.Fatal(err)
	}
	hook := &blockBeforeWrite{Backend: be}
	hook.block = func() {
		if err := direct.PutContact(ctx, store.Contact{AccountID: "acc_1", Address: "race@x.com", Trust: store.TrustBlocked}); err != nil {
			t.Fatal(err)
		}
	}
	row, err := store.New(hook).ApplyContactBatch(ctx, store.ContactBatchRow{RequestID: "send1", Owner: "owner", AccountID: "acc_1"}, []string{"race@x.com"})
	if err != nil {
		t.Fatal(err)
	}
	if len(row.Applied) != 0 || len(row.Skipped) != 1 {
		t.Fatalf("row = %+v, want race@x.com skipped", row)
	}
	if c, _ := direct.GetContact(ctx, "acc_1", "race@x.com"); c.Trust != store.TrustBlocked {
		t.Fatalf("the batch overwrote a block set mid-write: %+v", c)
	}
}
