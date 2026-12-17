package store_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/accounts/store/sqlite"
)

// beforeLogo runs a step just before the first write that stores a logo, as a
// second tab acting between the upload's read and its write would.
type beforeLogo struct {
	store.Backend
	step func()
}

func (b *beforeLogo) Transact(ctx context.Context, ops []store.Op) error {
	last := ops[len(ops)-1]
	if f := b.step; f != nil && last.Kind == store.OpPut && strings.HasPrefix(last.Item.PK, "LOGO#") {
		b.step = nil
		f()
	}
	return b.Backend.Transact(ctx, ops)
}

// logoRows counts stored logos, named by an account or not.
func logoRows(t *testing.T, b store.Backend) int {
	t.Helper()
	n := 0
	if err := b.Scan(context.Background(), "LOGO#", func(store.Item) error { n++; return nil }); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestDisconnectLeavesNoLogoBehind(t *testing.T) {
	ctx := context.Background()
	for name, run := range map[string]func(t *testing.T, st store.Store, be store.Backend, hook *beforeLogo){
		"an upload that loses the race to a disconnect stores nothing": func(t *testing.T, st store.Store, be store.Backend, hook *beforeLogo) {
			hook.step = func() {
				if err := st.DisconnectAccount(ctx, "pat", "acc_one", time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			if err := st.SetAccountLogo(ctx, "pat", "acc_one", []byte("png")); !errors.Is(err, store.ErrInvalidTransition) {
				t.Errorf("err = %v, want ErrInvalidTransition", err)
			}
		},
		"a logo whose account lost its id goes too": func(t *testing.T, st store.Store, be store.Backend, _ *beforeLogo) {
			if err := st.SetAccountLogo(ctx, "pat", "acc_one", []byte("png")); err != nil {
				t.Fatal(err)
			}
			// A build from before logos rewrites the record without logo_id.
			it, _, err := be.Get(ctx, "OWNER#pat", "ACCT#acc_one")
			if err != nil {
				t.Fatal(err)
			}
			it.Data = []byte(strings.Replace(string(it.Data), `"logo_id"`, `"dropped"`, 1))
			if err := be.Transact(ctx, []store.Op{{Kind: store.OpPut, Item: it}}); err != nil {
				t.Fatal(err)
			}
			if a, err := st.GetAccount(ctx, "pat", "acc_one"); err != nil || a.LogoID != "" || logoRows(t, be) != 1 {
				t.Fatalf("setup: logo id %q, %d rows, %v", a.LogoID, logoRows(t, be), err)
			}
			if err := st.DisconnectAccount(ctx, "pat", "acc_one", time.Now()); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			be, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "e.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer be.Close()
			hook := &beforeLogo{Backend: be}
			st := store.New(hook)
			if err := st.CreateAccount(ctx, store.Account{Owner: "pat", ID: "acc_one", Address: "a@x.example", Nickname: "Work"}); err != nil {
				t.Fatal(err)
			}
			run(t, st, be, hook)
			if a, err := st.GetAccount(ctx, "pat", "acc_one"); err != nil || a.Status != store.StatusDisconnected || a.LogoID != "" {
				t.Errorf("account after: status %s, logo %q, %v", a.Status, a.LogoID, err)
			}
			if n := logoRows(t, be); n != 0 {
				t.Errorf("%d logo rows left behind", n)
			}
		})
	}
}
