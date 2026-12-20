// Package selectlink parses the ids of a one-link bundle, /approve/queue?select=a,b.
// The link only pre-selects rows; it never approves anything.
package selectlink

import (
	"regexp"
	"strings"
)

// Max is the most ids a link may select (store.MaxBulk).
const Max = 25

var idRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// Parse splits the select value, drops malformed and repeated ids, and keeps at
// most Max.
func Parse(raw string) []string {
	var out []string
	seen := map[string]bool{}
	for _, p := range strings.Split(raw, ",") {
		p = strings.TrimSpace(p)
		if !idRE.MatchString(p) || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
		if len(out) == Max {
			break
		}
	}
	return out
}
