package main

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/change-fabric/moose/internal/accounts/palette"
	"github.com/change-fabric/moose/internal/accounts/store"
	emailsqlite "github.com/change-fabric/moose/internal/accounts/store/sqlite"
	"github.com/change-fabric/moose/internal/email/provider"
)

func seed(t *testing.T, st store.Store, nick, addr string, idx int, color, pattern string) store.Account {
	t.Helper()
	a := store.Account{
		Owner: "owner", ID: store.NewAccountID(), Provider: store.ProviderGoogle, ProviderUID: addr, Address: addr,
		Nickname: nick, ColorIndex: idx, Color: color, Pattern: pattern, Status: store.StatusOK, HourlyCap: store.DefaultHourlyCap,
		Caps: provider.Capabilities{Threads: true}, RefreshToken: []byte("sealed-" + addr),
	}
	if err := st.CreateAccount(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestMigrateLegacyIndexToHex(t *testing.T) {
	ctx := context.Background()
	st, err := emailsqlite.OpenStore(ctx, filepath.Join(t.TempDir(), "email.db"))
	if err != nil {
		t.Fatal(err)
	}
	// Index 2 is Yellow in the first pass; index 14 is Yellow again with the
	// second-pass overlay; the third account already has a stored look.
	first := seed(t, st, "One", "one@x.example", 2, "", "")
	second := seed(t, st, "Two", "two@x.example", 14, "", "")
	done := seed(t, st, "Three", "three@x.example", 3, "#4269b1", "dots")

	var out bytes.Buffer
	rep, err := migrate(ctx, st, []string{"owner"}, true, &out)
	if err != nil || rep.Migrated != 2 || rep.Skipped != 1 {
		t.Fatalf("dry run = %+v, %v", rep, err)
	}
	if !strings.Contains(out.String(), "would migrate") || !strings.Contains(out.String(), "dry run") {
		t.Errorf("dry run output does not say so:\n%s", out.String())
	}
	if got, _ := st.GetAccount(ctx, "owner", first.ID); got.Color != "" || got.Pattern != "" {
		t.Fatalf("a dry run wrote color %q pattern %q", got.Color, got.Pattern)
	}

	out.Reset()
	if rep, err = migrate(ctx, st, []string{"owner"}, false, &out); err != nil || rep.Migrated != 2 || rep.Skipped != 1 {
		t.Fatalf("run = %+v, %v", rep, err)
	}
	for _, c := range []struct {
		a          store.Account
		color, pat string
	}{
		{first, "#f0e800", palette.PatternSolid},
		{second, "#f0e800", palette.PatternDiagonal},
		{done, "#4269b1", "dots"}, // untouched
	} {
		got, _ := st.GetAccount(ctx, "owner", c.a.ID)
		if got.Color != c.color || got.Pattern != c.pat || got.ColorIndex != c.a.ColorIndex || string(got.RefreshToken) != string(c.a.RefreshToken) {
			t.Errorf("%s: color %q pattern %q index %d token %q", c.a.Address, got.Color, got.Pattern, got.ColorIndex, got.RefreshToken)
		}
	}

	// A second run changes nothing: no writes, no version bump.
	before, _ := st.GetAccount(ctx, "owner", first.ID)
	if rep, err = migrate(ctx, st, []string{"owner"}, false, &out); err != nil || rep.Migrated != 0 || rep.Skipped != 3 {
		t.Fatalf("second run = %+v, %v", rep, err)
	}
	if after, _ := st.GetAccount(ctx, "owner", first.ID); after.Version != before.Version {
		t.Errorf("second run bumped the version %d -> %d", before.Version, after.Version)
	}
}
