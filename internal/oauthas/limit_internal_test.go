package oauthas

import (
	"fmt"
	"testing"
	"time"
)

func TestWindowBoundsPerKeyAndInTotal(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	w := newWindow(time.Minute, 2, 5)
	if !w.allow("a", now) || !w.allow("a", now) || w.allow("a", now) {
		t.Fatal("per-key limit of 2 not held")
	}
	for i, k := range []string{"b", "c", "d"} {
		if !w.allow(k, now) {
			t.Fatalf("hit %d refused under the total", i)
		}
	}
	if w.allow("e", now) {
		t.Fatal("global limit of 5 not held for a new key")
	}
	if !w.allow("a", now.Add(time.Minute)) {
		t.Fatal("the window did not turn over")
	}
}

func TestWindowCapsTrackedKeys(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	w := newWindow(time.Minute, 1, maxKeys*2)
	for i := range maxKeys {
		w.allow(fmt.Sprint(i), now)
	}
	if w.allow("new", now) || len(w.counts) != maxKeys {
		t.Fatalf("tracked %d keys, want at most %d", len(w.counts), maxKeys)
	}
}
