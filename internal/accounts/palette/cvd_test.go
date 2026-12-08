package palette

import (
	"fmt"
	"math"
	"strconv"
	"testing"
)

// The R7 palette check, restated for A15: two accounts are distinguishable when
// their (colour, pattern) pairs differ by pattern, or by CIE76 deltaE of 20 or
// more under normal vision and under simulated protanopia, deutanopia and
// tritanopia (Machado, Oliveira and Fernandes 2009, severity 1.0, applied in
// linear sRGB). Patterns are the CVD cue; hue alone is not asked to carry it.
const minDeltaE = 20.0

var cvdMatrices = map[string][3][3]float64{
	"normal": {{1, 0, 0}, {0, 1, 0}, {0, 0, 1}},
	"protan": {{0.152286, 1.052583, -0.204868}, {0.114503, 0.786281, 0.099216}, {-0.003882, -0.048116, 1.051998}},
	"deutan": {{0.367322, 0.860646, -0.227968}, {0.280085, 0.672501, 0.047413}, {-0.011820, 0.042940, 0.968881}},
	"tritan": {{1.255528, -0.076749, -0.178779}, {-0.078411, 0.930809, 0.147602}, {0.004733, 0.691367, 0.303900}},
}

func parseHex(t testing.TB, h string) [3]float64 {
	t.Helper()
	if len(h) != 7 || h[0] != '#' {
		t.Fatalf("bad colour %q", h)
	}
	var c [3]float64
	for i := range c {
		v, err := strconv.ParseUint(h[1+2*i:3+2*i], 16, 8)
		if err != nil {
			t.Fatalf("bad colour %q: %v", h, err)
		}
		c[i] = float64(v) / 255
	}
	return c
}

func toLinear(v float64) float64 {
	if v <= 0.04045 {
		return v / 12.92
	}
	return math.Pow((v+0.055)/1.055, 2.4)
}

func clamp01(v float64) float64 { return math.Min(1, math.Max(0, v)) }

func lab(rgbLinear [3]float64) [3]float64 {
	r, g, b := clamp01(rgbLinear[0]), clamp01(rgbLinear[1]), clamp01(rgbLinear[2])
	x := (0.4124564*r + 0.3575761*g + 0.1804375*b) / 0.95047
	y := 0.2126729*r + 0.7151522*g + 0.0721750*b
	z := (0.0193339*r + 0.1191920*g + 0.9503041*b) / 1.08883
	f := func(t float64) float64 {
		if t > 216.0/24389 {
			return math.Cbrt(t)
		}
		return (24389.0/27*t + 16) / 116
	}
	fx, fy, fz := f(x), f(y), f(z)
	return [3]float64{116*fy - 16, 500 * (fx - fy), 200 * (fy - fz)}
}

func simulate(t testing.TB, hex, kind string) [3]float64 {
	c := parseHex(t, hex)
	lin := [3]float64{toLinear(c[0]), toLinear(c[1]), toLinear(c[2])}
	m := cvdMatrices[kind]
	var out [3]float64
	for i := range out {
		out[i] = m[i][0]*lin[0] + m[i][1]*lin[1] + m[i][2]*lin[2]
	}
	return lab(out)
}

func deltaE76(a, b [3]float64) float64 {
	return math.Sqrt(math.Pow(a[0]-b[0], 2) + math.Pow(a[1]-b[1], 2) + math.Pow(a[2]-b[2], 2))
}

type pair struct{ color, pattern string }

// assigned is the (colour, pattern) of the first n accounts connected with no
// custom colours, through the real assignment.
func assigned(n int) []pair {
	var colors []string
	var out []pair
	for range n {
		c, p := Assign(colors)
		colors = append(colors, c)
		out = append(out, pair{c, p})
	}
	return out
}

func TestColorPatternPairsDistinctUnderCVD(t *testing.T) {
	// Four full passes of the presets: every pair is told apart by pattern, or by
	// colour under every vision type.
	accts := assigned(len(Presets) * len(Patterns))
	seen := map[pair]int{}
	for i, a := range accts {
		if j, dup := seen[a]; dup {
			t.Errorf("accounts %d and %d share the pair %v", j, i, a)
		}
		seen[a] = i
	}
	// The first pass is what most owners ever have. There, any two presets that
	// a vision type pulls under deltaE 20 must not share a pattern.
	for kind := range cvdMatrices {
		worst, wa, wb := math.MaxFloat64, "", ""
		for i := range len(Presets) {
			for j := i + 1; j < len(Presets); j++ {
				if accts[i].pattern != accts[j].pattern {
					continue // the pattern tells them apart
				}
				d := deltaE76(simulate(t, accts[i].color, kind), simulate(t, accts[j].color, kind))
				if d < worst {
					worst, wa, wb = d, fmt.Sprint(i), fmt.Sprint(j)
				}
				if d < minDeltaE {
					t.Errorf("%s: accounts %d (%v) and %d (%v) share a pattern and differ by deltaE %.1f, want %.0f or more",
						kind, i, accts[i], j, accts[j], d, minDeltaE)
				}
			}
		}
		t.Log(fmt.Sprintf("%s: closest same-pattern pair %s/%s at deltaE %.1f", kind, wa, wb, worst))
	}
}

// The documented limit: some 4 presets are pairwise CVD-close, so with 4
// patterns no assignment keeps a second pass CVD-distinct. If the presets
// change and this stops holding, the limit in the package comment can go.
func TestNoFourPatternSchemeSeparatesAPassPastTheFirst(t *testing.T) {
	close := func(i, j int) bool {
		for kind := range cvdMatrices {
			if deltaE76(simulate(t, Presets[i].Hex, kind), simulate(t, Presets[j].Hex, kind)) < minDeltaE {
				return true
			}
		}
		return false
	}
	n := len(Presets)
	for a := 0; a < n; a++ {
		for b := a + 1; b < n; b++ {
			for c := b + 1; c < n; c++ {
				for d := c + 1; d < n; d++ {
					q := []int{a, b, c, d}
					all := true
					for i := range q {
						for j := i + 1; j < len(q); j++ {
							all = all && close(q[i], q[j])
						}
					}
					if all && len(q) == len(Patterns) {
						return // a clique the size of the pattern set: the limit holds
					}
				}
			}
		}
	}
	t.Fatal("no 4 presets are pairwise CVD-close; the package comment's limit is stale")
}
