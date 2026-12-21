package store_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/accounts/store/sqlite"
)

func TestNormalizeSignature(t *testing.T) {
	for in, want := range map[string]string{
		"":                        "",
		"\n \n":                   "",
		"Pat  \r\nACME\t\n\n":     "Pat\nACME",
		"\n\nPat\n\n\nACME":       "Pat\n\n\nACME",
		"Pat\tDoe":                "Pat\tDoe",
		strings.Repeat("é", 1000): strings.Repeat("é", 1000),
	} {
		if got, err := store.NormalizeSignature(in); err != nil || got != want {
			t.Errorf("NormalizeSignature(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{strings.Repeat("x", 1001), "a\x00b", "a\x1bb", "a\rb", "\xff"} {
		if _, err := store.NormalizeSignature(bad); !errors.Is(err, store.ErrInvalidSignature) {
			t.Errorf("NormalizeSignature(%q) err = %v, want ErrInvalidSignature", bad, err)
		}
	}
}

func TestUpdateAccountSignature(t *testing.T) {
	ctx := context.Background()
	be, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "e.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer be.Close()
	st := store.New(be)
	if err := st.CreateAccount(ctx, store.Account{Owner: "pat", ID: "acc_one", Address: "a@x.example", Nickname: "Work"}); err != nil {
		t.Fatal(err)
	}
	get := func() string {
		a, err := st.GetAccount(ctx, "pat", "acc_one")
		if err != nil {
			t.Fatal(err)
		}
		return a.Signature
	}
	if err := st.UpdateAccount(ctx, "pat", "acc_one", store.AccountPatch{Signature: store.Ptr("Pat  \nACME\n")}); err != nil || get() != "Pat\nACME" {
		t.Fatalf("set: %q, %v", get(), err)
	}
	if err := st.UpdateAccount(ctx, "pat", "acc_one", store.AccountPatch{Signature: store.Ptr("a\x00")}); !errors.Is(err, store.ErrInvalidSignature) || get() != "Pat\nACME" {
		t.Fatalf("invalid: %q, %v", get(), err)
	}
	if err := st.UpdateAccount(ctx, "pat", "acc_one", store.AccountPatch{Nickname: store.Ptr("Home")}); err != nil || get() != "Pat\nACME" {
		t.Fatalf("an unrelated patch touched the signature: %q, %v", get(), err)
	}
	if err := st.UpdateAccount(ctx, "pat", "acc_one", store.AccountPatch{Signature: store.Ptr("")}); err != nil || get() != "" {
		t.Fatalf("clear: %q, %v", get(), err)
	}
}
