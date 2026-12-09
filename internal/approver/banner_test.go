package approver_test

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/accounts/palette"
	"github.com/change-fabric/moose/internal/approver/api"
)

func TestBannerShowsTheAccountInItsPaletteColour(t *testing.T) {
	h := newHarness(t)
	last := &api.LastSent{At: t0.Add(-3 * time.Hour), Recipients: 2}
	id := h.create(sendBody(work, sendOpts{Last: last})).RequestID
	body := h.get("/approve/r/" + id).Body

	for _, want := range []string{
		`class="banner acct ab"`,
		`.ab{--acct:#1010f8;--acct-ink:#ffffff;`, // a preview with only color_index: the legacy first colour
		`class="strip pat-solid"`,
		`>Work</p>`, // nickname, large
		`<span class="local">alice</span><wbr><span class="at">@</span><span class="domain">example.com</span>`, // local part and domain separated
		`class="dn">Alice Doe`,                                    // display name
		`class="monogram" aria-hidden="true">W`,                   // monogram
		`Sending from &middot; ` + palette.LegacyAt(0).Name,       // colour named in text, not by colour alone
		`Last sent from this account 3h ago to 2 recipients`,      // metadata-only context
		`Approving confirms: Send from Work (alice@example.com).`, // approving names the account (D7)
		`role="region" aria-label="Sending account: Work, alice@example.com, colour ` + palette.LegacyAt(0).Name + `"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("banner lacks %q", want)
		}
	}
	if strings.Contains(body, "Similar saved account") {
		t.Error("a look-alike warning appeared with no look-alike account")
	}
	// The banner comes before the message it frames, and the page has one h1.
	if strings.Index(body, `role="region"`) > strings.Index(body, `Hello Bob`) {
		t.Error("the banner is not above the message")
	}
	if strings.Count(body, "<h1>") != 1 {
		t.Errorf("%d h1 elements", strings.Count(body, "<h1>"))
	}
}

func TestEnableBannerNamesTheActionAndShowsTheAddressOnce(t *testing.T) {
	h := newHarness(t)
	bare := acct{"acc_bare", "f3muletown@gmail.com", "f3muletown@gmail.com", "", 1, "", ""}
	body := h.get("/approve/r/" + h.create(enableBody(bare, "en-bare")).RequestID).Body
	if !strings.Contains(body, `Approving confirms: Enable sending from f3muletown@gmail.com.`) {
		t.Error("the enable button does not name the action and the address once")
	}
	if strings.Contains(body, `class="nick"`) {
		t.Error("the nickname fallback repeats the address in the banner")
	}
	if !strings.Contains(body, `class="addr lead"`) {
		t.Error("the address is not the lead line when there is no nickname")
	}
	if strings.Contains(body, `.addr{margin:.25rem 0 0;font-family:var(--mono)`) || strings.Contains(body, `<span class="mono">f3muletown`) {
		t.Error("the address is set in mono; addresses use the sans stack")
	}
	if !strings.Contains(body, `role="region" aria-label="Sending account: f3muletown@gmail.com`) {
		t.Error("the banner region lost its label")
	}

	named := h.get("/approve/r/" + h.create(enableBody(work, "en-work")).RequestID).Body
	if !strings.Contains(named, `Approving confirms: Enable sending from Work (alice@example.com).`) {
		t.Error("the enable button does not name the nickname and address")
	}
	if !strings.Contains(named, `<p class="nick">Work</p>`) {
		t.Error("a real nickname is not shown")
	}
}

func TestBannerFallsBackToLegacyIndex(t *testing.T) {
	h := newHarness(t)
	// Previews sealed before the deploy carry only color_index.
	for _, idx := range []int{0, 5, 11, 12, 13, 25, 36} {
		a := acct{"acc_" + string(rune('a'+idx%26)), "Acct" + string(rune('A'+idx%26)), "x" + string(rune('a'+idx%26)) + "@example.com", "", idx, "", ""}
		id := h.create(sendBody(a, sendOpts{Draft: "d"})).RequestID
		body := h.get("/approve/r/" + id).Body
		c := palette.LegacyAt(idx)
		if want := `class="strip pat-` + palette.LegacyPattern(idx) + `"`; !strings.Contains(body, want) {
			t.Errorf("color_index %d: page lacks %q", idx, want)
		}
		if want := `.ab{--acct:` + c.Hex + `;--acct-ink:` + c.Ink + `;`; !strings.Contains(body, want) {
			t.Errorf("color_index %d: stylesheet lacks %q", idx, want)
		}
		if want := `Sending from &middot; ` + c.Name; !strings.Contains(body, want) {
			t.Errorf("color_index %d: page does not name the colour %q", idx, c.Name)
		}
	}
	if palette.LegacyPattern(13) == palette.PatternSolid {
		t.Fatal("legacy account 14 has no pattern overlay")
	}
}

func TestBannerShowsStoredHexAndPattern(t *testing.T) {
	h := newHarness(t)
	for _, c := range []struct{ hex, pattern, name string }{
		{"#4269b1", "dots", "Blue"},
		{"#FFFFFF", "diagonal", "Custom"}, // near-white, upper case in the preview
		{"#000000", "crosshatch", "Custom"},
		{"#b8638d", "solid", "Rose"},
	} {
		a := acct{"acc_x", "Stored", "stored@example.com", "", 7, c.hex, c.pattern}
		body := h.get("/approve/r/" + h.create(sendBody(a, sendOpts{Draft: "d-" + c.hex + c.pattern})).RequestID).Body
		d, _ := palette.Derive(c.hex)
		for _, want := range []string{
			`class="strip pat-` + c.pattern + `"`,
			`.ab{--acct:` + d.Hex + `;--acct-ink:` + d.Ink + `;--acct-tint:` + d.Tint + `;--acct-tint-dark:` + d.TintDark + `;--acct-border:` + d.Border + `;--acct-ring:` + d.Ring + `;--acct-pat:` + d.Overlay + `}`,
			`Sending from &middot; ` + c.name,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("%s %s: page lacks %q", c.hex, c.pattern, want)
			}
		}
		if strings.Contains(body, "Legacy") || strings.Contains(body, palette.LegacyAt(7).Hex) {
			t.Errorf("%s: a stored colour fell back to the legacy palette", c.hex)
		}
	}
}

func TestBannerNeverEmitsAHostileColour(t *testing.T) {
	h := newHarness(t)
	for _, bad := range []string{"red;}</style><script>alert(1)</script>", "url(https://evil.example/x)", "#12345", "expression(1)"} {
		a := acct{"acc_y", "Hostile", "hostile@example.com", "", 2, bad, "dots\"><script>"}
		body := h.get("/approve/r/" + h.create(sendBody(a, sendOpts{Draft: "d-" + bad[:3]})).RequestID).Body
		if strings.Contains(body, "evil.example") || strings.Contains(body, "alert(1)") || strings.Contains(body, "expression(") {
			t.Errorf("hostile colour %q reached the page", bad)
		}
		// It falls back to the legacy palette for color_index 2 (Yellow) and
		// the legacy pattern rule.
		if want := `.ab{--acct:` + palette.LegacyAt(2).Hex + `;`; !strings.Contains(body, want) {
			t.Errorf("hostile colour %q did not fall back: no %q", bad, want)
		}
		if !strings.Contains(body, `class="strip pat-solid"`) {
			t.Errorf("hostile pattern was not replaced for %q", bad)
		}
	}
}

func TestLookAlikeFixtureShowsTheWarningWithHighlights(t *testing.T) {
	h := newHarness(t)
	siblings := []api.Sibling{
		// Cyrillic a (U+0430) in place of the Latin a.
		{AccountID: "s1", Nickname: "Old work", Address: "аlice@example.com", DisplayName: "Someone Else"},
		// rn for m, two edits away.
		{AccountID: "s2", Nickname: "Typo", Address: "alice@exarnple.com", DisplayName: "Other"},
		// Same display name, nothing like the address.
		{AccountID: "s3", Nickname: "Namesake", Address: "totally.different@elsewhere.example", DisplayName: "alice doe"},
		// Not similar at all.
		{AccountID: "s4", Nickname: "Unrelated", Address: "zed@unrelated.example", DisplayName: "Zed"},
	}
	id := h.create(sendBody(work, sendOpts{Siblings: siblings})).RequestID
	body := h.get("/approve/r/" + id).Body

	if n := strings.Count(body, `class="match"`); n != 3 || strings.Count(body, `class="lookalike" role="alert"`) != 1 {
		t.Fatalf("%d warnings, want 3 (Old work, Typo, Namesake) in one alert", n)
	}
	for _, want := range []string{
		"</span> (Old work)",
		"<mark>а</mark>lice@example.com", // theirs: the Cyrillic letter marked
		"<mark>a</mark>lice@example.com", // ours: the Latin letter marked
		"</span> (Typo)",
		"alice@exa<mark>rn</mark>ple.com", // theirs: rn marked
		"alice@exa<mark>m</mark>ple.com",  // ours: m marked
		"look-alike characters",
		"similar email address",
		"</span> (Namesake)",
		"same display name", "<dt>Shared display name</dt><dd>alice doe</dd>",
		"Check the address before you approve.",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("look-alike warnings lack %q", want)
		}
	}
	if strings.Contains(body, "Unrelated") {
		t.Error("an unrelated account triggered a warning")
	}
	// Nearest first: the Cyrillic swap (1 edit) before the rn/m swap (2).
	if strings.Index(body, "(Old work)") > strings.Index(body, "(Typo)") {
		t.Error("warnings are not ordered nearest first")
	}
	// The warnings sit directly under the banner, before the message.
	if strings.Index(body, "(Old work)") > strings.Index(body, "Hello Bob") {
		t.Error("the warnings come after the message")
	}
}

func TestPageRespectsAccessibilityRules(t *testing.T) {
	h := newHarness(t)
	id := h.create(sendBody(work, sendOpts{})).RequestID
	body := h.get("/approve/r/" + id).Body
	for _, want := range []string{
		`<html lang="en">`, `<meta name="viewport"`, `<main id="main"`,
		`--target:44px`, `min-height:var(--target);min-width:var(--target)`, // 44px, the handoff target
		`@media (prefers-reduced-motion:no-preference)`,
		`:focus-visible`,
		`aria-live="polite"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	// No fixed pixel widths that break 200% zoom.
	if regexp.MustCompile(`(?m)[^-]width:\d+px`).MatchString(body) {
		t.Error("the stylesheet fixes a pixel width")
	}
	// Transitions only for people who have not asked for reduced motion.
	for _, m := range regexp.MustCompile(`transition:[^;}]*`).FindAllStringIndex(body, -1) {
		before := body[:m[0]]
		if i := strings.LastIndex(before, "@media"); i < 0 || !strings.Contains(before[i:], "prefers-reduced-motion:no-preference") {
			t.Error("a transition is outside the no-preference media query")
		}
	}
}

func TestSemanticPreviewSaysSentContentWillMatchTheseFields(t *testing.T) {
	h := newHarness(t)
	ms := h.create(sendBody(work, sendOpts{Semantic: true})).RequestID
	body := h.get("/approve/r/" + ms).Body
	for _, want := range []string{"Sent content will match these fields", "Approved snapshot sha256", "Hello Bob"} {
		if !strings.Contains(body, want) {
			t.Errorf("Microsoft preview lacks %q", want)
		}
	}
	if strings.Contains(body, "RFC822 sha256") {
		t.Error("a semantic preview must not claim exact RFC822 bytes")
	}
	g := h.create(sendBody(work, sendOpts{Draft: "draft-2"})).RequestID
	gbody := h.get("/approve/r/" + g).Body
	if strings.Contains(gbody, "Sent content will match these fields") || !strings.Contains(gbody, "RFC822 sha256") {
		t.Error("a byte-exact preview must keep its wording")
	}
}

// The queue swatch carries the account's stored pattern and its overlay rule.
func TestQueueSwatchShowsStoredPattern(t *testing.T) {
	h := newHarness(t)
	h.enroll()
	a := acct{"acc_q", "Stored", "stored@example.com", "", 0, "#b8638d", "crosshatch"}
	h.create(sendBody(a, sendOpts{Draft: "q1"}))
	body := h.get("/approve/queue", h.queueLogin()).Body
	d, _ := palette.Derive("#b8638d")
	for _, want := range []string{
		`class="swatch acct ag`, ` pat-crosshatch"`,
		`;--acct-pat:` + d.Overlay + `}`,
		`.swatch.pat-crosshatch{background-image:conic-gradient(color-mix(in srgb,var(--acct-pat) 30%,transparent)`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("queue lacks %q", want)
		}
	}
}

func TestStandaloneChipsWarnRatherThanAlarm(t *testing.T) {
	h := newHarness(t)
	h.enroll()
	body := h.get("/approve/r/" + h.create(sendBody(work, sendOpts{})).RequestID).Body
	if !strings.Contains(body, `.chip{color:var(--warning);background:var(--warning-soft)`) || strings.Contains(body, `.chip{color:var(--error)`) {
		t.Error("soft flags are styled as errors; the handoff reserves error for danger or failure")
	}
	if !strings.Contains(body, `<span class="chip neutral">`) {
		t.Error("the proposed trust change is not shown as neutral")
	}
}
