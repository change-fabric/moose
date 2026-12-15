package connect_test

import (
	"strings"
	"testing"

	"github.com/change-fabric/moose/internal/accounts/connect"
	"github.com/change-fabric/moose/internal/accounts/connect/connecttest"
)

// TestCatalogListsActiveBeforeComingSoon: every client gets the picker order
// from the catalog, active providers first, coming-soon last, and each group
// keeps its fixed order.
func TestCatalogListsActiveBeforeComingSoon(t *testing.T) {
	order := func(reg *connect.Registry) string {
		var out []string
		for _, e := range reg.Catalog() {
			out = append(out, e.ID+":"+string(e.Availability))
		}
		return strings.Join(out, " ")
	}
	cases := []struct {
		name string
		reg  *connect.Registry
		want string
	}{
		{"google only", connecttest.GoogleOnly(), "google:active microsoft:coming_soon proton:coming_soon"},
		{"microsoft enabled", connecttest.WithMicrosoft(), "google:active microsoft:active proton:coming_soon"},
	}
	for _, c := range cases {
		if got := order(c.reg); got != c.want {
			t.Errorf("%s: order = %q, want %q", c.name, got, c.want)
		}
	}
}
