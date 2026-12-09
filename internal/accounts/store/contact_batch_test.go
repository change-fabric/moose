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
	row, err := store.New(hook).ApplyContactBatch(ctx, store.ContactBatchRow{RequestID: "send1", Owner: "pat", AccountID: "acc_1"}, []string{"race@x.com"})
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
