// Package redact rewrites returned content before it leaves moose. It holds
// the hand-written patterns from redaction.patterns and the opt-in presets
// from redaction.presets. Every match becomes Marker.
//
// Presets are pattern matching, not detection: they miss PII written in forms
// they do not expect and can redact look-alikes. They reduce exposure; they
// are not a guarantee.
package redact

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// Marker replaces every redacted span, for patterns and presets alike.
const Marker = "[REDACTED]"

// rule rewrites one class of match in a string.
type rule func(string) string

// Redactor applies presets, then hand-written patterns, in order.
type Redactor struct{ rules []rule }

// New compiles patterns and expands presets. An invalid pattern or an
// unknown preset name is an error that names it.
func New(patterns, presets []string) (*Redactor, error) {
	r := &Redactor{}
	for _, name := range presets {
		p, ok := presetRules[name]
		if !ok {
			return nil, fmt.Errorf("unknown redaction preset %q (known: %s)", name, strings.Join(PresetNames(), ", "))
		}
		r.rules = append(r.rules, p)
	}
	for _, p := range patterns {
		re, err := regexp.Compile(p)
		if err != nil {
			return nil, fmt.Errorf("invalid redaction pattern %q: %w", p, err)
		}
		r.rules = append(r.rules, func(s string) string { return re.ReplaceAllString(s, Marker) })
	}
	return r, nil
}

// Apply returns s with every rule applied. A nil Redactor returns s.
func (r *Redactor) Apply(s string) string {
	if r == nil {
		return s
	}
	for _, f := range r.rules {
		s = f(s)
	}
	return s
}

// PresetNames lists the known preset names, sorted.
func PresetNames() []string {
	out := make([]string, 0, len(presetRules))
	for k := range presetRules {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

var presetRules = map[string]rule{
	"email":       checked(emailRE, nil, func(s string, i, _ int) bool { return isWordByte(s[i]) }),
	"phone":       checked(phoneRE, nil, isPhoneNeighbor),
	"us_ssn":      checked(ssnRE, validSSN, isNumberNeighbor),
	"credit_card": cards,
}

var (
	emailRE = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}`)
	// NANP with separators, optional +1 or 1 prefix: (212) 555-0123,
	// 212-555-0123, 212.555.0123, +1 212 555 0123. Or E.164: +14155550123.
	phoneRE = regexp.MustCompile(`(?:\+?1[ .-]?)?(?:\([2-9]\d{2}\) ?|[2-9]\d{2}[ .-])[2-9]\d{2}[ .-]\d{4}|\+[1-9]\d{7,14}`)
	// Dashed SSNs only: 123-45-6789.
	ssnRE = regexp.MustCompile(`\d{3}-\d{2}-\d{4}`)
	// A run of digit groups joined by single spaces or dashes. cards picks
	// card numbers out of it.
	digitRunRE = regexp.MustCompile(`\d+(?:[ -]\d+)*`)
)

// checked returns a rule that replaces matches of re when valid (nil means
// always) accepts them and neither neighbor byte satisfies bad (dir is -1
// for the byte before the match, 1 for the byte after), so a match
// inside a longer token is left alone.
func checked(re *regexp.Regexp, valid func(string) bool, bad func(s string, i, dir int) bool) rule {
	return func(s string) string {
		locs := re.FindAllStringIndex(s, -1)
		if locs == nil {
			return s
		}
		var b strings.Builder
		last := 0
		for _, l := range locs {
			if l[0] > 0 && bad(s, l[0]-1, -1) || l[1] < len(s) && bad(s, l[1], 1) {
				continue
			}
			if valid != nil && !valid(s[l[0]:l[1]]) {
				continue
			}
			b.WriteString(s[last:l[0]])
			b.WriteString(Marker)
			last = l[1]
		}
		b.WriteString(s[last:])
		return b.String()
	}
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isWordByte(c byte) bool {
	return isDigit(c) || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_'
}

// isNumberNeighbor rejects a match glued to more digits or dashes, so part of
// a longer number is never redacted on its own.
func isNumberNeighbor(s string, i, _ int) bool { return isDigit(s[i]) || s[i] == '-' }

// isPhoneNeighbor also rejects plus signs, letters and a dot that joins more
// text, so 1.2.3.4 style versions, IPs and identifiers stay readable while a
// sentence-ending period does not block a match.
func isPhoneNeighbor(s string, i, dir int) bool {
	c := s[i]
	if c == '.' {
		j := i + dir
		return j >= 0 && j < len(s) && isWordByte(s[j])
	}
	return isWordByte(c) || c == '-' || c == '+'
}

// cardShapes are the grouped card layouts: 4-4-4-4 with an optional fifth
// group of 1 to 3 digits, 4-6-5 (Amex), 4-6-4 (Diners). A single contiguous
// group of 13 to 19 digits is tried after them.
var cardShapes = [][]int{
	{4, 4, 4, 4, 3}, {4, 4, 4, 4, 2}, {4, 4, 4, 4, 1}, {4, 4, 4, 4},
	{4, 6, 5}, {4, 6, 4},
}

// cardCheck is called once per candidate shape tried; tests count calls to
// bound the work.
var cardCheck = func() {}

// cards redacts Luhn-valid card numbers. It splits runs of digit groups
// joined by one space or dash into groups. A group with a letter or digit
// glued to it (only possible at a run's ends) cannot be part of a card. At
// each group it takes the first shape that matches whole groups and passes
// Luhn. Overlapping windows are merged and the union is redacted, failing
// toward redaction. Each group tries at most 7 candidates.
func cards(s string) string {
	var b strings.Builder
	last := 0
	for _, l := range digitRunRE.FindAllStringIndex(s, -1) {
		var gs, ge []int
		for i := l[0]; i < l[1]; i++ {
			if isDigit(s[i]) && (i == l[0] || !isDigit(s[i-1])) {
				gs = append(gs, i)
			}
			if isDigit(s[i]) && (i+1 == l[1] || !isDigit(s[i+1])) {
				ge = append(ge, i+1)
			}
		}
		lo, hi := 0, len(gs) // usable groups are [lo, hi)
		if l[0] > 0 && isWordByte(s[l[0]-1]) {
			lo = 1
		}
		if l[1] < len(s) && isWordByte(s[l[1]]) {
			hi--
		}
		cs, ce := -1, -1 // current merged window, in groups
		flush := func() {
			if cs >= 0 {
				b.WriteString(s[last:gs[cs]])
				b.WriteString(Marker)
				last = ge[ce]
			}
		}
		for g := lo; g < hi; g++ {
			end := cardAt(s, gs[:hi], ge[:hi], g)
			if end < 0 {
				continue
			}
			if cs >= 0 && g <= ce {
				ce = max(ce, end)
				continue
			}
			flush()
			cs, ce = g, end
		}
		flush()
	}
	b.WriteString(s[last:])
	return b.String()
}

// cardAt returns the index of the last group of a Luhn-valid card starting
// at group g, or -1.
func cardAt(s string, gs, ge []int, g int) int {
	glen := func(i int) int { return ge[i] - gs[i] }
	for _, shape := range cardShapes {
		cardCheck()
		if g+len(shape) > len(gs) {
			continue
		}
		ok := true
		for k, n := range shape {
			if glen(g+k) != n {
				ok = false
				break
			}
		}
		end := g + len(shape) - 1
		if ok && luhnDigits(s[gs[g]:ge[end]]) {
			return end
		}
	}
	cardCheck()
	if n := glen(g); n >= 13 && n <= 19 && luhnDigits(s[gs[g]:ge[g]]) {
		return g
	}
	return -1
}

// validSSN drops numbers the SSA never issues: area 000, 666 or 9xx, group
// 00, serial 0000.
func validSSN(m string) bool {
	area, group, serial := m[0:3], m[4:6], m[7:11]
	return area != "000" && area != "666" && area[0] != '9' && group != "00" && serial != "0000"
}

// luhnDigits reports whether the digits of m pass the Luhn checksum.
func luhnDigits(m string) bool {
	sum, double := 0, false
	for i := len(m) - 1; i >= 0; i-- {
		c := m[i]
		if !isDigit(c) {
			continue
		}
		d := int(c - '0')
		if double {
			if d *= 2; d > 9 {
				d -= 9
			}
		}
		sum += d
		double = !double
	}
	return sum%10 == 0
}
