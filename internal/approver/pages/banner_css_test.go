package pages

import (
	"strings"
	"testing"
)

// On a phone the banner stays a row, so its text column must be allowed to
// shrink below its content (min-width:0) and a long unbroken nickname must
// break anywhere; otherwise .banner's overflow:hidden clips the name.
func TestBannerTextColumnShrinksAndWraps(t *testing.T) {
	for _, want := range []string{".banner-body>div:last-child{min-width:0}", "overflow-wrap:anywhere}"} {
		if !strings.Contains(css(), want) {
			t.Errorf("approver CSS lacks %s", want)
		}
	}
}

// Deny is as wide and as tall as Approve, so neither reads as the lesser
// target; the decide bar has a max-width so "as wide" stays sane on desktop.
func TestDenyMatchesApproveSize(t *testing.T) {
	for _, want := range []string{"#decide #approve,#decide #deny,", "min-height:3.5rem;font-size:1.2rem}", "#decide{max-width:40rem}"} {
		if !strings.Contains(css(), want) {
			t.Errorf("approver CSS lacks %s", want)
		}
	}
}
