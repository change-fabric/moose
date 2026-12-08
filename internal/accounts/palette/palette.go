// Package palette is the set of account colours (R7, A15). Each account stores
// a hex Color and a Pattern. New accounts get the next unused of the 8
// Presets; any valid #rrggbb is accepted as a custom colour, and Derive builds
// the contrast-safe foreground, tints and ring for it.
//
// The pattern, not the hue, is the colour vision deficiency cue: it is assigned
// from creation order and never changes with the colour. Within the first 8
// accounts, presets that a deficiency pulls close together never share a
// pattern. Past 8 that cannot hold with 4 patterns: Blue, Teal, Green and Slate
// are pairwise close under some deficiency, so they already use all 4 patterns
// in the first pass and a second Blue must share one with them. From the 9th
// account on, (colour, pattern) pairs stay unique but not CVD-distinct.
// TestNoFourPatternSchemeSeparatesAPassPastTheFirst pins that limit.
//
// Accounts created before the stored Color existed carry only a ColorIndex into
// Legacy, the original 12 colours. They keep rendering through LegacyAt until
// cmd/moose-migrate-colors writes their hex, and previews sealed before the
// deploy fall back the same way.
package palette

import (
	"fmt"
	"math"
	"regexp"
	"strings"
)

// Color is one palette entry.
type Color struct {
	Name string
	// Hex is the swatch colour. Ink is the text colour with at least 4.5:1
	// contrast against Hex.
	Hex, Ink string
}

// Custom is the colour name of any hex that is not a preset.
const Custom = "Custom"

// Pattern names, in assignment order.
const (
	PatternSolid      = "solid"
	PatternDiagonal   = "diagonal"
	PatternDots       = "dots"
	PatternCrosshatch = "crosshatch"
)

// Patterns are the overlays, in assignment order.
var Patterns = []string{PatternSolid, PatternDiagonal, PatternDots, PatternCrosshatch}

// Presets are the 8 colours offered by default, in assignment order.
var Presets = []Color{
	{"Blue", "#4269b1", "#ffffff"},
	{"Violet", "#8253a6", "#ffffff"},
	{"Crimson", "#b34456", "#ffffff"},
	{"Amber", "#a77c28", "#000000"},
	{"Teal", "#287f79", "#ffffff"},
	{"Green", "#4c7950", "#ffffff"},
	{"Slate", "#64748b", "#ffffff"},
	{"Rose", "#b8638d", "#000000"},
}

// Legacy is the original 12-colour palette keyed by ColorIndex. It is kept for
// the migration and for previews sealed before accounts stored a hex.
var Legacy = []Color{
	{"Blue", "#1010f8", "#ffffff"},
	{"Crimson", "#a00000", "#ffffff"},
	{"Yellow", "#f0e800", "#1a1a1a"},
	{"Jade", "#48a078", "#1a1a1a"},
	{"Violet", "#6000a0", "#ffffff"},
	{"Orange", "#e07828", "#1a1a1a"},
	{"Cyan", "#60f8f8", "#1a1a1a"},
	{"Orchid", "#a04890", "#ffffff"},
	{"Navy", "#100840", "#ffffff"},
	{"Lime", "#b8f098", "#1a1a1a"},
	{"Maroon", "#500010", "#ffffff"},
	{"Lavender", "#c088f8", "#1a1a1a"},
}

// LegacyAt returns the legacy colour for a colour_index, wrapping after
// len(Legacy).
func LegacyAt(index int) Color {
	if index < 0 {
		index = -index
	}
	return Legacy[index%len(Legacy)]
}

// LegacyPattern returns the overlay the legacy rule gave a colour_index: solid
// for the first pass of 12, then diagonal, dots and crosshatch.
func LegacyPattern(index int) string {
	if index < 0 {
		index = -index
	}
	return Patterns[(index/len(Legacy))%len(Patterns)]
}

var hexRE = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

// NormalizeHex returns the canonical lowercase #rrggbb form of s.
func NormalizeHex(s string) (string, bool) {
	if !hexRE.MatchString(s) {
		return "", false
	}
	return strings.ToLower(s), true
}

// ValidPattern reports whether p is one of Patterns.
func ValidPattern(p string) bool {
	for _, q := range Patterns {
		if p == q {
			return true
		}
	}
	return false
}

// PresetIndex is the index of the preset with this hex, or -1.
func PresetIndex(hex string) int {
	h, ok := NormalizeHex(hex)
	if !ok {
		return -1
	}
	for i, p := range Presets {
		if p.Hex == h {
			return i
		}
	}
	return -1
}

// Name is the preset name for a hex, then the legacy name (so a migrated
// account keeps the name it had), or Custom.
func Name(hex string) string {
	if i := PresetIndex(hex); i >= 0 {
		return Presets[i].Name
	}
	if h, ok := NormalizeHex(hex); ok {
		for _, c := range Legacy {
			if c.Hex == h {
				return c.Name
			}
		}
	}
	return Custom
}

// Assign picks the colour and pattern for an account created when `existing`
// accounts already have the given colours (empty for an account that has none
// stored yet). It takes the next unused preset in order; when all 8 are used it
// takes the least used, ties broken by the lowest preset index. A custom colour
// counts as using no preset. The pattern comes from creation order alone, so it
// never depends on the colour: it cycles every account and shifts one step each
// full pass of the presets, so a reused preset never repeats its pattern.
func Assign(existingColors []string) (color, pattern string) {
	uses := make([]int, len(Presets))
	for _, c := range existingColors {
		if i := PresetIndex(c); i >= 0 {
			uses[i]++
		}
	}
	best := 0
	for i := range uses {
		if uses[i] < uses[best] {
			best = i
		}
	}
	return Presets[best].Hex, PatternFor(len(existingColors))
}

// UsedColor is the colour an existing account occupies for Assign. An account
// with no stored colour (created before colours were stored) occupies the
// preset its ColorIndex points at, so new accounts continue past it instead of
// restarting at the first preset.
func UsedColor(color string, colorIndex int) string {
	if color != "" {
		return color
	}
	if colorIndex < 0 {
		colorIndex = -colorIndex
	}
	return Presets[colorIndex%len(Presets)].Hex
}

// PatternAlpha is how strongly each overlay is painted, in the Overlay colour.
var PatternAlpha = map[string]float64{PatternDiagonal: 0.28, PatternDots: 0.35, PatternCrosshatch: 0.3}

// PatternCSS is the overlay rules for the selector prefix sel (for example
// ".pat-" or ".swatch.pat-"), painted in the CSS colour variable v. Every
// surface draws patterns from here, so the contrast test covers them all.
func PatternCSS(sel, v string) string {
	mix := func(p string) string {
		return fmt.Sprintf("color-mix(in srgb,var(%s) %d%%,transparent)", v, int(math.Round(PatternAlpha[p]*100)))
	}
	return fmt.Sprintf("%sdiagonal{background-image:repeating-linear-gradient(45deg,%s 0 4px,transparent 4px 9px)}\n", sel, mix(PatternDiagonal)) +
		fmt.Sprintf("%sdots{background-image:radial-gradient(%s 2px,transparent 2px);background-size:8px 8px}\n", sel, mix(PatternDots)) +
		fmt.Sprintf("%scrosshatch{background-image:conic-gradient(%s 25%%,transparent 0 50%%,%s 0 75%%,transparent 0);background-size:10px 10px}\n", sel, mix(PatternCrosshatch), mix(PatternCrosshatch))
}

// OverPattern is the background behind text where an overlay is painted:
// hex with the pattern's Overlay mixed in at its alpha.
func OverPattern(d Derived, pattern string) string {
	return format(mix(parse(d.Hex), parse(d.Overlay), PatternAlpha[pattern]))
}

// passOrder is the pattern index of each of the first 8 accounts. Presets that
// a colour vision deficiency pulls close together never share a pattern in
// this pass, which TestColorPatternPairsDistinctUnderCVD pins. Each later pass
// shifts it one step.
var passOrder = [8]int{0, 1, 0, 2, 1, 3, 2, 3}

// PatternFor is the stored pattern for the account created n-th (0 based).
func PatternFor(n int) string {
	if n < 0 {
		n = -n
	}
	return Patterns[(passOrder[n%len(passOrder)]+n/len(passOrder))%len(Patterns)]
}

// Look is what a surface needs to draw one account.
type Look struct {
	Name, Hex, Ink, Pattern string
	// D is every derived value for Hex, ready to emit as custom properties.
	D Derived
	// Legacy is true when the look came from a colour_index, not a stored hex.
	Legacy bool
}

// Resolve is the one place that turns an account's stored fields into a look.
// A valid stored colour wins; otherwise colour_index selects from Legacy. An
// empty or invalid stored pattern falls back to the legacy rule.
func Resolve(color, pattern string, colorIndex int) Look {
	hex, ok := NormalizeHex(color)
	if !ok {
		c := LegacyAt(colorIndex)
		p := pattern
		if !ValidPattern(p) {
			p = LegacyPattern(colorIndex)
		}
		d, _ := Derive(c.Hex)
		return Look{Name: c.Name, Hex: c.Hex, Ink: c.Ink, Pattern: p, D: d, Legacy: true}
	}
	p := pattern
	if !ValidPattern(p) {
		p = LegacyPattern(colorIndex)
	}
	d, _ := Derive(hex)
	return Look{Name: Name(hex), Hex: hex, Ink: d.Ink, Pattern: p, D: d}
}

// Derived is every value a surface needs for one hex, all valid #rrggbb.
type Derived struct {
	Hex string
	// Ink is black or white, whichever has at least 4.5:1 against Hex.
	Ink string
	// Tint is Hex mixed into the light surface, TintDark into the dark one.
	// Neutral content (SurfaceInk on Tint, SurfaceInkDark on TintDark) stays at
	// 4.5:1 or better.
	Tint, TintDark string
	// Overlay is the pattern colour: the opposite of Ink, so a pattern
	// pushes the background away from the text and never lowers its contrast.
	Overlay string
	// Border is Hex pulled toward its ink for a visible edge on Hex.
	Border string
	// Ring is an outline with at least 3:1 against both surfaces, so a
	// near-white or near-black swatch is still visible in either theme.
	Ring string
}

// Surfaces and neutral content the derived tints are checked against.
const (
	SurfaceLight   = "#ffffff"
	SurfaceDark    = "#18191d"
	SurfaceInk     = "#1c1b19"
	SurfaceInkDark = "#f2efe8"
)

// Derive builds the Derived set for any valid #rrggbb. ok is false for
// anything else, so a raw string never reaches CSS.
func Derive(hex string) (Derived, bool) {
	h, ok := NormalizeHex(hex)
	if !ok {
		return Derived{}, false
	}
	rgb := parse(h)
	ink := "#ffffff"
	if contrast(h, "#000000") > contrast(h, "#ffffff") {
		ink = "#000000"
	}
	overlay := "#000000"
	if ink == "#000000" {
		overlay = "#ffffff"
	}
	d := Derived{
		Hex: h, Ink: ink, Overlay: overlay,
		Tint:     format(mix(parse(SurfaceLight), rgb, 0.12)),
		TintDark: format(mix(parse(SurfaceDark), rgb, 0.12)),
		Border:   format(mix(rgb, parse(ink), 0.35)),
	}
	ring := rgb
	for range 40 {
		l := luminance(format(ring))
		switch {
		case l > 0.28:
			ring = mix(ring, [3]float64{0, 0, 0}, 0.08)
		case l < 0.16:
			ring = mix(ring, [3]float64{1, 1, 1}, 0.08)
		default:
			d.Ring = format(ring)
			return d, true
		}
	}
	d.Ring = format(ring)
	return d, true
}

func parse(h string) [3]float64 {
	var c [3]float64
	for i := range c {
		var v int
		fmt.Sscanf(h[1+2*i:3+2*i], "%02x", &v)
		c[i] = float64(v) / 255
	}
	return c
}

func format(c [3]float64) string {
	r := func(v float64) int { return int(math.Round(math.Min(1, math.Max(0, v)) * 255)) }
	return fmt.Sprintf("#%02x%02x%02x", r(c[0]), r(c[1]), r(c[2]))
}

// mix returns a*(1-t) + b*t, per channel in sRGB.
func mix(a, b [3]float64, t float64) [3]float64 {
	var o [3]float64
	for i := range o {
		o[i] = a[i]*(1-t) + b[i]*t
	}
	return o
}

func luminance(hex string) float64 {
	c := parse(hex)
	ch := func(v float64) float64 {
		if v <= 0.03928 {
			return v / 12.92
		}
		return math.Pow((v+0.055)/1.055, 2.4)
	}
	return 0.2126*ch(c[0]) + 0.7152*ch(c[1]) + 0.0722*ch(c[2])
}

// Contrast is the WCAG contrast ratio of two #rrggbb colours.
func Contrast(a, b string) float64 { return contrast(a, b) }

func contrast(a, b string) float64 {
	la, lb := luminance(a), luminance(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}
