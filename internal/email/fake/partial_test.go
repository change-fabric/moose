package fake_test

import (
	"context"
	"testing"

	"github.com/change-fabric/moose/internal/email/provider"
)

func TestPartialSearchReturnsNoHitsAndACursor(t *testing.T) {
	p := seeded()
	p.PartialSearch = true
	res, err := p.Search(context.Background(), provider.Query{})
	if err != nil || !res.Partial || res.NextCursor == "" || len(res.Messages) != 0 {
		t.Fatalf("%+v, %v", res, err)
	}
}
