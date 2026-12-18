package view

import (
	"slices"
	"sort"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/change-fabric/moose/internal/approver/api"
)

// Segment is a run of an address, marked when it differs from the look-alike.
type Segment struct {
	Text string `json:"text"`
	Diff bool   `json:"diff,omitempty"`
}

// Warning says another connected account could be mistaken for this one.
type Warning struct {
	Nickname string `json:"nickname"`
	Address  string `json:"address"`
	// Reasons are "similar email address", "look-alike characters" or
	// "same display name" or "same address, different account".
	Reasons []string `json:"reasons"`
	// Provider and Services say what the other account is. A sibling at the
	// same address shows them so the two are told apart.
	Provider string   `json:"source,omitempty"`
	Services []string `json:"services,omitempty"`
	// SharedName is the display name both accounts use, when that matched.
	SharedName string `json:"shared_name,omitempty"`
	// Ours and Theirs are the two addresses with the differing characters marked.
	Ours   []Segment `json:"ours"`
	Theirs []Segment `json:"theirs"`
}

// Account is the account being approved, as far as the check needs.
type Account struct {
	ID, Nickname, Address, DisplayName string
}

const (
	reasonSameAddress = "same address, different account"
	// reasonSameName is the one reason that says nothing about the address:
	// the owner's own accounts all carry the owner's name.
	reasonSameName = "same display name"
)

// LookAlikes returns a warning for every other account that is within
// Levenshtein distance 2 of the address, shares its confusable skeleton
// (a curated subset of Unicode TR39: Cyrillic and Greek letters that read as
// Latin, plus rn/m, vv/w and cl/d), or has the same display name. Warnings are
// ordered nearest first.
func LookAlikes(self Account, others []api.Sibling) []Warning {
	ws, _ := lookAlikes(self, others)
	return ws
}

// match is a sibling that could be mistaken for the account, and why.
type match struct {
	sibling api.Sibling
	reasons []string
}

// lookAlikes is LookAlikes, also returning the matches the warnings came from,
// so the logo is decided from the same comparison the owner is shown.
func lookAlikes(self Account, others []api.Sibling) ([]Warning, []match) {
	type scored struct {
		w    Warning
		dist int
	}
	var found []scored
	var matches []match
	for _, o := range others {
		reasons, dist := compare(self, o)
		if len(reasons) == 0 {
			continue
		}
		matches = append(matches, match{o, reasons})
		shared := ""
		if slices.Contains(reasons, reasonSameName) {
			shared = strings.TrimSpace(o.DisplayName)
		}
		ours, theirs := diffSegments(strings.TrimSpace(self.Address), strings.TrimSpace(o.Address))
		if nameOnly(reasons) || reasons[0] == reasonSameAddress {
			// Unrelated addresses: marking their differences is noise.
			ours, theirs = []Segment{{Text: strings.TrimSpace(self.Address)}}, []Segment{{Text: strings.TrimSpace(o.Address)}}
		}
		found = append(found, scored{Warning{Nickname: o.Nickname, Address: o.Address, Provider: o.Provider, Services: o.Services, Reasons: reasons, SharedName: shared, Ours: ours, Theirs: theirs}, dist})
	}
	sort.SliceStable(found, func(i, j int) bool { return found[i].dist < found[j].dist })
	out := make([]Warning, len(found))
	for i, f := range found {
		out[i] = f.w
	}
	return out, matches
}

// compare returns why o could be mistaken for self, empty when it could not,
// and the edit distance between their addresses.
func compare(self Account, o api.Sibling) (reasons []string, dist int) {
	selfAddr := strings.ToLower(strings.TrimSpace(self.Address))
	oAddr := strings.ToLower(strings.TrimSpace(o.Address))
	sameAddr := oAddr == selfAddr
	if sameAddr {
		// The account itself is skipped. Another account with the same
		// address (a Proton mailbox and a Google calendar) is not.
		if self.ID == "" || o.AccountID == "" || o.AccountID == self.ID {
			return nil, 0
		}
		reasons = append(reasons, reasonSameAddress)
	}
	dist = levenshtein([]rune(selfAddr), []rune(oAddr))
	if !sameAddr && dist <= 2 {
		reasons = append(reasons, "similar email address")
	}
	if !sameAddr && Skeleton(selfAddr) == Skeleton(oAddr) {
		reasons = append(reasons, "look-alike characters")
	}
	if dn := normName(self.DisplayName); dn != "" && dn == normName(o.DisplayName) {
		reasons = append(reasons, reasonSameName)
	}
	return reasons, dist
}

func nameOnly(reasons []string) bool {
	return len(reasons) == 1 && reasons[0] == reasonSameName
}

// logoBeside returns logo when it may stand beside the account's address,
// empty when it could vouch for the wrong account. Beside an address that looks
// like this one, or the same address on another account, the address has to
// speak for itself. Beside an account that only shares the display name the
// logo tells the two apart, unless that account wears the same stored picture
// (digest is its SHA-256, so a re-encoded or resized copy is not caught) or one
// that could not be compared. Without a digest the logo is left out beside any
// look-alike. The siblings are as they stood when the request was made.
func logoBeside(logo, digest string, matches []match) string {
	for _, m := range matches {
		o := m.sibling
		switch {
		case !nameOnly(m.reasons), digest == "":
			return ""
		case o.HasLogo && (o.LogoSHA256 == "" || o.LogoSHA256 == digest):
			return ""
		}
	}
	return logo
}

func normName(s string) string {
	return strings.Join(strings.Fields(strings.ToLower(norm.NFKC.String(s))), " ")
}

func levenshtein(a, b []rune) int {
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}

// diffSegments aligns a with b by edit distance and marks the runes of each
// that have no counterpart in the other (substituted, inserted or deleted).
func diffSegments(a, b string) (aSegs, bSegs []Segment) {
	ra, rb := []rune(a), []rune(b)
	n, m := len(ra), len(rb)
	d := make([][]int, n+1)
	for i := range d {
		d[i] = make([]int, m+1)
		d[i][0] = i
	}
	for j := 1; j <= m; j++ {
		d[0][j] = j
	}
	for i := 1; i <= n; i++ {
		for j := 1; j <= m; j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			d[i][j] = min(d[i-1][j]+1, d[i][j-1]+1, d[i-1][j-1]+cost)
		}
	}
	markA, markB := make([]bool, n), make([]bool, m)
	i, j := n, m
	for i > 0 || j > 0 {
		switch {
		case i > 0 && j > 0 && ra[i-1] == rb[j-1] && d[i][j] == d[i-1][j-1]:
			i, j = i-1, j-1
		case i > 0 && j > 0 && d[i][j] == d[i-1][j-1]+1:
			markA[i-1], markB[j-1] = true, true
			i, j = i-1, j-1
		case i > 0 && d[i][j] == d[i-1][j]+1:
			markA[i-1] = true
			i--
		default:
			markB[j-1] = true
			j--
		}
	}
	return segments(ra, markA), segments(rb, markB)
}

func segments(rs []rune, mark []bool) []Segment {
	var out []Segment
	for i, r := range rs {
		if len(out) > 0 && out[len(out)-1].Diff == mark[i] {
			out[len(out)-1].Text += string(r)
			continue
		}
		out = append(out, Segment{Text: string(r), Diff: mark[i]})
	}
	return out
}

// confusables maps letters of other scripts that read as Latin to their Latin
// lookalike. It is a curated subset of the TR39 confusables data: the
// characters attackers use for address typosquats.
var confusables = map[rune]rune{
	// Cyrillic
	'а': 'a', 'с': 'c', 'е': 'e', 'о': 'o', 'р': 'p', 'х': 'x', 'у': 'y', 'і': 'i', 'ј': 'j', 'ѕ': 's',
	'ԁ': 'd', 'һ': 'h', 'ԛ': 'q', 'ԝ': 'w', 'к': 'k', 'м': 'm', 'н': 'h', 'т': 't', 'в': 'b', 'ѡ': 'w',
	// Greek
	'α': 'a', 'ο': 'o', 'ρ': 'p', 'ν': 'v', 'ι': 'i', 'κ': 'k', 'τ': 't', 'ε': 'e', 'υ': 'u', 'χ': 'x', 'β': 'b',
	// Latin look-alikes
	'ı': 'i', 'ɡ': 'g', 'ɑ': 'a', 'ⅼ': 'l', 'ℓ': 'l', 'ǀ': 'l', '|': 'l', '1': 'l', '0': 'o',
}

// Skeleton reduces s to a form in which visually confusable strings are equal.
func Skeleton(s string) string {
	var b strings.Builder
	for _, r := range norm.NFKD.String(strings.ToLower(s)) {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		if m, ok := confusables[r]; ok {
			r = m
		}
		switch r {
		case 'm':
			b.WriteString("rn")
		case 'w':
			b.WriteString("vv")
		case 'd':
			b.WriteString("cl")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
