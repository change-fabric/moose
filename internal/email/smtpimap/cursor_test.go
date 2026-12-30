package smtpimap

import (
	"testing"

	"github.com/emersion/go-imap/v2"
)

// A cursor for a mailbox that was not searched yet (no time was left) must
// parse back, for one mailbox as for several.
func TestSearchCursorRoundTrips(t *testing.T) {
	cases := [][]boxPos{
		{{}},
		{{set: true, validity: 7, last: 40, window: 25}},
		{{set: true, validity: 7, last: 40, window: 25}, {done: true}},
		{{}, {set: true, validity: 9, last: 3}},
	}
	for _, in := range cases {
		out, err := parseSearchCursor(encodeSearchCursor(in), len(in))
		if err != nil {
			t.Fatalf("%+v: %v", in, err)
		}
		for i := range in {
			if out[i] != in[i] {
				t.Fatalf("box %d: got %+v want %+v", i, out[i], in[i])
			}
		}
	}
	if _, err := parseSearchCursor("m1~0~0", 1); err == nil {
		t.Fatal("a cursor for two mailboxes parsed for one")
	}
}

// TestCursorWindowIsClamped: a client-held cursor cannot ask for a first step
// above the maximum. A small one stands: a text search may have shrunk to it.
func TestCursorWindowIsClamped(t *testing.T) {
	for _, tc := range []struct {
		cursor string
		want   imap.UID
	}{
		{"v1.7.100.3", 3},
		{"v1.7.100.4000000000", maxSearchWindow},
		{"v1.7.100.500", 500},
		{"v1.7.100.0", 0},
	} {
		pos, err := parseSearchCursor(tc.cursor, 1)
		if err != nil || pos[0].window != tc.want {
			t.Errorf("%s: window %d, err %v; want %d", tc.cursor, pos[0].window, err, tc.want)
		}
	}
}
