package smtpimap

import "testing"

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
