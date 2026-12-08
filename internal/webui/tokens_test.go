package webui

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestTokensCarryHandoffNamesAndPlum(t *testing.T) {
	for _, want := range []string{
		"--canvas:", "--surface:", "--surface-subtle:", "--ink:", "--muted:", "--border:",
		"--accent:", "--on-accent:", "--accent-soft:", "--success:", "--success-soft:",
		"--error:", "--error-soft:", "--warning:", "--warning-soft:", "--warning-border:",
		"--focus:var(--accent)", "--radius-sm:", "--radius-lg:", "--space-1:", "--space-8:",
		"--text-xs:", "--text-3xl:", "--rail:", "--content-max:", "--queue-width:",
		"--nav-height:", "--gutter:", "--target:44px", "--font:", "--mono:",
	} {
		if !strings.Contains(Tokens, want) {
			t.Errorf("tokens.css lacks %q", want)
		}
	}
	light, dark, ok := strings.Cut(Tokens, "@media (prefers-color-scheme:dark)")
	if !ok {
		t.Fatal("tokens.css has no dark block")
	}
	if !strings.Contains(light, "--accent:#714C8C") {
		t.Error("light accent is not #714C8C")
	}
	if !strings.Contains(dark, "--accent:#B690CE") {
		t.Error("dark accent is not #B690CE")
	}
}

func TestSystemFontsOnly(t *testing.T) {
	for _, bad := range []string{"@import", "@font-face", "url(", "fonts.googleapis"} {
		if strings.Contains(Tokens+Base, bad) {
			t.Errorf("the shared stylesheet uses %q; system font stack only", bad)
		}
	}
}

// The old token names are gone from the shared sheets and from every Go page.
func TestNoLegacyTokenNames(t *testing.T) {
	legacy := regexp.MustCompile(`--(bg|card|fg|line|field|ok|bad|warn-fg|warn-bg|accent-ink|blue|blue-soft|paper)\b[^-]`)
	files := []string{
		"../approver/pages/views.go", "../approver/view/calendar.go",
		"../accounts/connect/page.go", "../oauthas/authorize.go",
	}
	srcs := map[string]string{"tokens.css": Tokens, "tokens.go Base": Base}
	for _, f := range files {
		b, err := os.ReadFile(filepath.FromSlash(f))
		if err != nil {
			t.Fatal(err)
		}
		srcs[f] = string(b)
	}
	for name, src := range srcs {
		if name == "tokens.css" {
			// --accent-ink is a color_check audit name there, declared once.
			src = strings.ReplaceAll(src, "--accent-ink:", "")
		}
		if m := legacy.FindString(src); m != "" {
			t.Errorf("%s still uses the legacy token %q", name, m)
		}
	}
}

// The redesign inputs ship with the repo; the handoff is pinned by hash only.
func TestRedesignInputsCommitted(t *testing.T) {
	for _, f := range []string{"moose-design-brief.pdf", "moose-art-direction.pdf", "README.md"} {
		if _, err := os.Stat(filepath.Join("..", "..", "docs", "redesign", f)); err != nil {
			t.Errorf("docs/redesign/%s: %v", f, err)
		}
	}
	readme, err := os.ReadFile(filepath.Join("..", "..", "docs", "redesign", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(readme), "847ee751ee8972e333e5a95074abd6282ea3c96176fc5db3fd7b0b62ec4155f3") {
		t.Error("docs/redesign/README.md lacks the handoff sha256")
	}
}

// The visible shifts from the old sheet: 14px body text and flat cards.
func TestBaseIsFlatAtFourteenPixels(t *testing.T) {
	if !strings.Contains(Tokens, "--text-base:14px") || !strings.Contains(Base, "font:var(--text-base)/20px") {
		t.Error("body text is not 14px via --text-base")
	}
	if strings.Contains(Base, "box-shadow") {
		t.Error("the shared sheet still draws a shadow; surfaces are flat")
	}
}

// Every var(--name) in a Go file under internal/ is declared in the shared
// sheet or in that file, so no page reads a removed name.
func TestEveryPageTokenIsDeclared(t *testing.T) {
	use := regexp.MustCompile(`var\((--[a-z0-9-]+)`)
	decl := regexp.MustCompile(`(--[a-z0-9-]+):`)
	shared := map[string]bool{}
	for _, m := range decl.FindAllStringSubmatch(Tokens+Base, -1) {
		shared[m[1]] = true
	}
	err := filepath.WalkDir("..", func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		local := map[string]bool{}
		for _, m := range decl.FindAllStringSubmatch(string(b), -1) {
			local[m[1]] = true
		}
		for _, m := range use.FindAllStringSubmatch(string(b), -1) {
			if !shared[m[1]] && !local[m[1]] {
				t.Errorf("%s reads undeclared token %s", p, m[1])
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
