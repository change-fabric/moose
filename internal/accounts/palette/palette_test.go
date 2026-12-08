package palette

import (
	"fmt"
	"strings"
	"testing"
)

func TestPresetsInkContrast(t *testing.T) {
	if len(Presets) != 8 || len(Legacy) != 12 {
		t.Fatalf("palette has %d presets and %d legacy colours, want 8 and 12", len(Presets), len(Legacy))
	}
	for _, set := range [][]Color{Presets, Legacy} {
		names, hexes := map[string]bool{}, map[string]bool{}
		for _, c := range set {
			if names[c.Name] || hexes[c.Hex] {
				t.Errorf("%s %s duplicates another", c.Name, c.Hex)
			}
			names[c.Name], hexes[c.Hex] = true, true
			if _, ok := NormalizeHex(c.Hex); !ok {
				t.Errorf("%s: %q is not a canonical hex", c.Name, c.Hex)
			}
			if r := Contrast(c.Hex, c.Ink); r < 4.5 {
				t.Errorf("%s: ink contrast %.2f is below 4.5:1", c.Name, r)
			}
		}
	}
}

func TestDeriveAnyHex(t *testing.T) {
	steps := []int{0, 1, 51, 102, 128, 153, 204, 254, 255}
	n := 0
	for _, r := range steps {
		for _, g := range steps {
			for _, b := range steps {
				hex := fmt.Sprintf("#%02X%02x%02X", r, g, b) // mixed case in, canonical out
				d, ok := Derive(hex)
				if !ok {
					t.Fatalf("Derive(%s) refused a valid hex", hex)
				}
				n++
				if want := fmt.Sprintf("#%02x%02x%02x", r, g, b); d.Hex != want {
					t.Fatalf("Derive(%s).Hex = %s, want %s", hex, d.Hex, want)
				}
				for _, v := range []string{d.Ink, d.Tint, d.TintDark, d.Border, d.Ring} {
					if _, ok := NormalizeHex(v); !ok {
						t.Fatalf("%s: derived value %q is not a plain #rrggbb", hex, v)
					}
				}
				if c := Contrast(d.Hex, d.Ink); c < 4.5 {
					t.Errorf("%s: ink %s has %.2f:1, want 4.5:1", hex, d.Ink, c)
				}
				if c := Contrast(d.Tint, SurfaceInk); c < 4.5 {
					t.Errorf("%s: neutral ink on Tint %s has %.2f:1", hex, d.Tint, c)
				}
				if c := Contrast(d.TintDark, SurfaceInkDark); c < 4.5 {
					t.Errorf("%s: neutral ink on TintDark %s has %.2f:1", hex, d.TintDark, c)
				}
				for _, s := range []string{SurfaceLight, SurfaceDark} {
					if c := Contrast(d.Ring, s); c < 3 {
						t.Errorf("%s: ring %s on %s has %.2f:1, want 3:1 so near-white and near-black stay visible", hex, d.Ring, s, c)
					}
				}
			}
		}
	}
	if n < 700 {
		t.Fatalf("grid covered %d hexes", n)
	}
	for _, bad := range []string{"", "#fff", "ffffff", "#gggggg", "#ffffff;x", "red", "#ffffffff", "url(x)"} {
		if _, ok := Derive(bad); ok {
			t.Errorf("Derive(%q) accepted an invalid hex", bad)
		}
	}
}

func TestAssignNextUnusedThenLeastUsed(t *testing.T) {
	var have []string
	for i, p := range Presets {
		got, _ := Assign(have)
		if got != p.Hex {
			t.Fatalf("account %d got %s, want next unused %s", i, got, p.Hex)
		}
		have = append(have, got)
	}
	// All 8 used once: the lowest index wins the tie, then the next.
	for i := range 3 {
		got, _ := Assign(have)
		if got != Presets[i].Hex {
			t.Fatalf("second pass account %d got %s, want %s", i, got, Presets[i].Hex)
		}
		have = append(have, got)
	}
	// Presets 0..2 are used twice; the least used is preset 3.
	if got, _ := Assign(have); got != Presets[3].Hex {
		t.Fatalf("least used = %s, want %s", got, Presets[3].Hex)
	}
	// Custom colours, in any case, count as using no preset.
	got, _ := Assign([]string{"#123456", "#ABCDEF"})
	if got != Presets[0].Hex {
		t.Fatalf("after two custom colours got %s, want %s", got, Presets[0].Hex)
	}
	// A preset in upper case still counts as used.
	if got, _ := Assign([]string{"#4269B1"}); got != Presets[1].Hex {
		t.Fatalf("an upper-case preset was not counted as used: got %s", got)
	}
}

func TestPatternFollowsCreationOrderNotColour(t *testing.T) {
	// The same colour at two creation orders gets different patterns, and the
	// same order gets the same pattern whatever the colour.
	if PatternFor(0) != PatternSolid {
		t.Fatalf("first account pattern = %s", PatternFor(0))
	}
	for n := range 8 {
		if PatternFor(n) == PatternFor(n+8) {
			t.Errorf("accounts %d and %d (the same preset) share pattern %s", n, n+8, PatternFor(n))
		}
	}
	_, a := Assign([]string{"#111111", "#222222"})
	_, b := Assign([]string{"#4269b1", "#8253a6"})
	if a != b {
		t.Errorf("pattern depends on colour: %s vs %s", a, b)
	}
}

func TestLegacyFallback(t *testing.T) {
	for i := range 12 {
		if LegacyPattern(i) != PatternSolid {
			t.Errorf("legacy %d pattern = %s, want solid", i, LegacyPattern(i))
		}
	}
	if LegacyAt(12) != LegacyAt(0) || LegacyPattern(12) == PatternSolid {
		t.Errorf("legacy 12 = %v/%s, want index 0's colour with an overlay", LegacyAt(12), LegacyPattern(12))
	}
	if LegacyPattern(24) == LegacyPattern(12) {
		t.Error("third legacy pass reuses the second pass overlay")
	}
	l := Resolve("", "", 14)
	if !l.Legacy || l.Hex != Legacy[2].Hex || l.Name != "Yellow" {
		t.Errorf("Resolve with no stored colour = %+v", l)
	}
	if got := Resolve("#4269B1", "dots", 14); got.Legacy || got.Name != "Blue" || got.Pattern != "dots" || got.Hex != "#4269b1" {
		t.Errorf("Resolve with a stored preset = %+v", got)
	}
	if got := Resolve("#010203", "", 0); got.Name != Custom {
		t.Errorf("custom colour named %q", got.Name)
	}
	if got := Resolve("javascript:x", "", 1); !got.Legacy {
		t.Errorf("an invalid stored colour did not fall back: %+v", got)
	}
}

// Every preset under every pattern keeps its initial at 4.5:1 or better
// where the overlay is painted, and the CSS paints at the alphas checked here.
func TestPatternOverlayKeepsInkContrast(t *testing.T) {
	for _, p := range Presets {
		d, _ := Derive(p.Hex)
		for _, pat := range Patterns {
			bg := OverPattern(d, pat)
			if c := Contrast(d.Ink, bg); c < 4.5 {
				t.Errorf("%s with %s: ink %s on %s is %.2f:1, want 4.5:1", p.Name, pat, d.Ink, bg, c)
			}
		}
	}
	// The same over the 729-colour grid TestDeriveAnyHex samples, for custom colours.
	steps := []int{0, 1, 51, 102, 128, 153, 204, 254, 255}
	for _, r := range steps {
		for _, g := range steps {
			for _, b := range steps {
				d, _ := Derive(fmt.Sprintf("#%02x%02x%02x", r, g, b))
				for _, pat := range Patterns {
					if c := Contrast(d.Ink, OverPattern(d, pat)); c < 4.5 {
						t.Errorf("%s with %s: ink contrast %.2f:1", d.Hex, pat, c)
					}
				}
			}
		}
	}
	css := PatternCSS(".pat-", "--pat")
	for pat, a := range PatternAlpha {
		if want := fmt.Sprintf("color-mix(in srgb,var(--pat) %d%%,transparent)", int(a*100+0.5)); !strings.Contains(css, ".pat-"+pat+"{") || !strings.Contains(css, want) {
			t.Errorf("pattern CSS for %s lacks %q", pat, want)
		}
	}
	if strings.Contains(css, "rgba(0,0,0") {
		t.Error("pattern CSS still paints fixed black")
	}
}

// Accounts with no stored colour occupy the preset their ColorIndex points
// at, so a new account continues after them instead of restarting at Blue.
func TestUsedColorContinuesPastLegacyAccounts(t *testing.T) {
	used := []string{UsedColor("", 0), UsedColor("", 1), UsedColor("", 2)}
	if c, _ := Assign(used); c != Presets[3].Hex {
		t.Fatalf("after three legacy accounts Assign gave %s, want preset 3 %s", c, Presets[3].Hex)
	}
	if UsedColor("#010203", 5) != "#010203" {
		t.Error("a stored colour was replaced")
	}
}

// A migrated account (legacy hex and pattern written by moose-migrate-colors)
// resolves to the same hex, pattern and name as before the migration, which is
// what every surface draws through Resolve.
func TestMigratedAccountLooksUnchanged(t *testing.T) {
	for i := range len(Legacy) * len(Patterns) {
		before := Resolve("", "", i)
		after := Resolve(LegacyAt(i).Hex, LegacyPattern(i), i)
		if after.Hex != before.Hex || after.Pattern != before.Pattern || after.Name != before.Name {
			t.Errorf("index %d: before %s %s %s, after migration %s %s %s", i, before.Hex, before.Pattern, before.Name, after.Hex, after.Pattern, after.Name)
		}
	}
}
