package tailnetdial

import (
	"context"
	"testing"
	"time"
)

// TestTailnetTimeoutsAreTheDocumentedValues pins the numbers the docs and the
// PR state: join 10 s, peer lookup 5 s, dial 5 s, whole call 30 s, retire 5 min.
func TestTailnetTimeoutsAreTheDocumentedValues(t *testing.T) {
	d := New(nil, Options{})
	if d.opt.JoinTimeout != 10*time.Second || d.opt.PeerLookupTimeout != 5*time.Second || d.opt.DialTimeout != 5*time.Second || d.opt.RetireDelay != 5*time.Minute {
		t.Fatalf("defaults = %+v", d.opt)
	}
	if RequestBudget != 30*time.Second {
		t.Fatalf("RequestBudget = %s", RequestBudget)
	}
}

// TestTSNetNodeSettings pins the tsnet settings: ephemeral, tag:moose-lambda,
// OAuth secret as an ephemeral pre-authorized key, state under the temp dir.
func TestTSNetNodeSettings(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	n, err := NewTSNetFactory(func(context.Context) (string, string, error) { return "id", "sekret", nil })(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	node := n.(*tsnetNode)
	defer node.Close()
	s := node.srv
	if !s.Ephemeral || len(s.AdvertiseTags) != 1 || s.AdvertiseTags[0] != "tag:moose-lambda" {
		t.Fatalf("ephemeral=%v tags=%v", s.Ephemeral, s.AdvertiseTags)
	}
	if s.AuthKey != "sekret?ephemeral=true&preauthorized=true" {
		t.Fatal("auth key is not the OAuth secret with the ephemeral, pre-authorized suffix")
	}
	if s.Dir != node.dir {
		t.Fatalf("dir = %q", s.Dir)
	}
}
