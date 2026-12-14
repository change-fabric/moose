package fanout_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/change-fabric/moose/internal/accounts/fanout"
	"github.com/change-fabric/moose/internal/accounts/store"
)

func TestResolveOneNeverGuesses(t *testing.T) {
	g := store.ServiceGrant{}
	all := []store.Account{
		{ID: "acc_a", Provider: "smtpimap", Address: "pat@x.example", Services: map[string]store.ServiceGrant{"mail": g}},
		{ID: "acc_b", Provider: "google", Address: "pat@x.example", Services: map[string]store.ServiceGrant{"calendar": g}},
		{ID: "acc_c", Provider: "google", Address: "kim@x.example", Services: map[string]store.ServiceGrant{"mail": g, "calendar": g}},
	}
	if a, err := fanout.ResolveOne(all, "acc_b"); err != nil || a.ID != "acc_b" {
		t.Errorf("by id = %v, %v", a.ID, err)
	}
	if a, err := fanout.ResolveOne(all, "kim@x.example"); err != nil || a.ID != "acc_c" {
		t.Errorf("unique address = %v, %v", a.ID, err)
	}
	_, err := fanout.ResolveOne(all, "PAT@x.example")
	var amb *fanout.AmbiguousError
	if !errors.As(err, &amb) || len(amb.Candidates) != 2 || !strings.Contains(err.Error(), "services: calendar") || !strings.Contains(err.Error(), "smtpimap") {
		t.Errorf("shared address err = %v", err)
	}
	for _, ref := range []string{"all", "group:work"} {
		if _, err := fanout.ResolveOne(all, ref); !errors.Is(err, fanout.ErrNameOne) {
			t.Errorf("%s err = %v", ref, err)
		}
	}
	var nf *fanout.NotFoundError
	if _, err := fanout.ResolveOne(all, "nobody@x.example"); !errors.As(err, &nf) {
		t.Errorf("unknown err = %v", err)
	}
}
