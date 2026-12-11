package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const mod = "github.com/change-fabric/moose/"

// profile builds a coverprofile where pkg has total statements, covered of them hit.
func profile(entries map[string][2]int) string {
	var b strings.Builder
	b.WriteString("mode: atomic\n")
	for pkg, tc := range entries {
		for i := 0; i < tc[0]; i++ {
			count := 0
			if i < tc[1] {
				count = 1
			}
			fmt.Fprintf(&b, "%s%s/f.go:%d.1,%d.2 1 %d\n", mod, pkg, i+1, i+1, count)
		}
	}
	return b.String()
}

func write(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func floorsFile(t *testing.T, dir, name string, floors map[string]string) string {
	t.Helper()
	var b strings.Builder
	b.WriteString(defaultGoHeader + "\n")
	for k, v := range floors {
		fmt.Fprintf(&b, "%s%s %s\n", mod, k, v)
	}
	return write(t, dir, name, b.String())
}

func do(args ...string) (int, string) {
	var out, errb bytes.Buffer
	code := run(args, &out, &errb, func(string) string { return "" })
	return code, out.String() + errb.String()
}

func doEnv(env map[string]string, args ...string) (int, string) {
	var out, errb bytes.Buffer
	code := run(args, &out, &errb, func(k string) string { return env[k] })
	return code, out.String() + errb.String()
}

func TestFloorsFailBelow(t *testing.T) {
	d := t.TempDir()
	prof := write(t, d, "c.out", profile(map[string][2]int{"internal/a": {10, 8}, "internal/b": {10, 10}}))
	fl := floorsFile(t, d, "f.txt", map[string]string{"internal/a": "90.0", "internal/b": "100.0"})
	code, out := do("-profile", prof, "-floors", fl)
	if code != 1 || !strings.Contains(out, "internal/a is 80.0%, below its floor 90.0%") {
		t.Fatalf("want failure naming internal/a, got %d %q", code, out)
	}
	if strings.Contains(out, "internal/b") {
		t.Fatalf("internal/b is at its floor and must not be named: %q", out)
	}
	fl = floorsFile(t, d, "f.txt", map[string]string{"internal/a": "80.0", "internal/b": "100.0"})
	if code, out := do("-profile", prof, "-floors", fl); code != 0 {
		t.Fatalf("at-floor should pass, got %d %q", code, out)
	}
}

func TestUpdateNeverLowers(t *testing.T) {
	d := t.TempDir()
	prof := write(t, d, "c.out", profile(map[string][2]int{"internal/a": {10, 5}, "internal/b": {10, 9}}))
	fl := floorsFile(t, d, "f.txt", map[string]string{"internal/a": "70.0", "internal/b": "50.0"})
	if code, out := do("-profile", prof, "-floors", fl, "-update"); code != 0 {
		t.Fatalf("update failed: %d %q", code, out)
	}
	got, _ := os.ReadFile(fl)
	if !strings.Contains(string(got), mod+"internal/a 70.0\n") {
		t.Fatalf("floor was lowered:\n%s", got)
	}
	if !strings.Contains(string(got), mod+"internal/b 90.0\n") {
		t.Fatalf("floor was not raised:\n%s", got)
	}
}

func TestNewPackageNeedsFloor(t *testing.T) {
	d := t.TempDir()
	prof := write(t, d, "c.out", profile(map[string][2]int{"internal/a": {10, 10}, "internal/new": {4, 4}}))
	fl := floorsFile(t, d, "f.txt", map[string]string{"internal/a": "100.0"})
	code, out := do("-profile", prof, "-floors", fl)
	if code != 1 || !strings.Contains(out, "internal/new has no floor") || !strings.Contains(out, "add a floor") {
		t.Fatalf("want add-a-floor failure, got %d %q", code, out)
	}
}

func TestExcludedPackagesAreSkipped(t *testing.T) {
	d := t.TempDir()
	prof := write(t, d, "c.out", profile(map[string][2]int{
		"internal/a":                           {2, 2},
		"internal/email/provider/providertest": {5, 0},
		"test/web/fixture":                     {5, 0},
	}))
	fl := floorsFile(t, d, "f.txt", map[string]string{"internal/a": "100.0"})
	if code, out := do("-profile", prof, "-floors", fl); code != 0 {
		t.Fatalf("helpers must be excluded, got %d %q", code, out)
	}
}

func TestMergedProfilesCountAHitFromEither(t *testing.T) {
	d := t.TempDir()
	p1 := write(t, d, "a.out", profile(map[string][2]int{"internal/s": {10, 3}}))
	// Same blocks, the first 3 hit in p1 and the rest hit in p2.
	var b strings.Builder
	b.WriteString("mode: atomic\n")
	for i := 0; i < 10; i++ {
		count := 0
		if i >= 3 {
			count = 1
		}
		fmt.Fprintf(&b, "%sinternal/s/f.go:%d.1,%d.2 1 %d\n", mod, i+1, i+1, count)
	}
	p2 := write(t, d, "b.out", b.String())
	fl := floorsFile(t, d, "f.txt", map[string]string{"internal/s": "100.0"})
	if code, out := do("-profile", p1, "-profile", p2, "-floors", fl); code != 0 {
		t.Fatalf("merged profiles should reach 100%%, got %d %q", code, out)
	}
}

func TestRiseThenRegressionFails(t *testing.T) {
	d := t.TempDir()
	fl := floorsFile(t, d, "f.txt", map[string]string{"internal/a": "50.0"})
	up := write(t, d, "up.out", profile(map[string][2]int{"internal/a": {10, 9}}))
	if code, out := do("-profile", up, "-floors", fl); code != 1 || !strings.Contains(out, "make cover-update") {
		t.Fatalf("an unrecorded rise must fail, got %d %q", code, out)
	}
	if code, out := do("-profile", up, "-floors", fl, "-update"); code != 0 {
		t.Fatalf("update: %d %q", code, out)
	}
	if code, out := do("-profile", up, "-floors", fl); code != 0 {
		t.Fatalf("recorded rise must pass, got %d %q", code, out)
	}
	down := write(t, d, "down.out", profile(map[string][2]int{"internal/a": {10, 7}}))
	if code, out := do("-profile", down, "-floors", fl); code != 1 || !strings.Contains(out, "below its floor 90.0%") {
		t.Fatalf("a drop after the raise must fail, got %d %q", code, out)
	}
}

func TestMissingRaiseFails(t *testing.T) {
	d := t.TempDir()
	prof := write(t, d, "c.out", profile(map[string][2]int{"internal/a": {100, 100}}))
	// 1.0 point above passes, more than 1.0 fails.
	fl := floorsFile(t, d, "f.txt", map[string]string{"internal/a": "99.0"})
	if code, out := do("-profile", prof, "-floors", fl); code != 0 {
		t.Fatalf("exactly one point above should pass, got %d %q", code, out)
	}
	fl = floorsFile(t, d, "f.txt", map[string]string{"internal/a": "98.9"})
	if code, out := do("-profile", prof, "-floors", fl); code != 1 || !strings.Contains(out, "raise the floor") {
		t.Fatalf("want missing-raise failure, got %d %q", code, out)
	}
}

func TestLoweredFloorFailsVsBase(t *testing.T) {
	d := t.TempDir()
	prof := write(t, d, "c.out", profile(map[string][2]int{"internal/a": {10, 8}}))
	base := floorsFile(t, d, "base.txt", map[string]string{"internal/a": "80.0"})
	fl := floorsFile(t, d, "f.txt", map[string]string{"internal/a": "75.0"})
	code, out := do("-profile", prof, "-floors", fl, "-base", base)
	if code != 1 || !strings.Contains(out, "floor lowered from 80.0% to 75.0%") {
		t.Fatalf("want lowered failure, got %d %q", code, out)
	}
}

func TestDeletedFloorFailsVsBase(t *testing.T) {
	d := t.TempDir()
	prof := write(t, d, "c.out", profile(map[string][2]int{"internal/a": {10, 8}}))
	base := floorsFile(t, d, "base.txt", map[string]string{"internal/a": "80.0", "internal/gone": "60.0"})
	fl := floorsFile(t, d, "f.txt", map[string]string{"internal/a": "80.0"})
	code, out := do("-profile", prof, "-floors", fl, "-base", base)
	if code != 1 || !strings.Contains(out, "internal/gone: floor removed") {
		t.Fatalf("want removed failure, got %d %q", code, out)
	}
}

func TestLowerAllowedWithOwnerLabel(t *testing.T) {
	d := t.TempDir()
	prof := write(t, d, "c.out", profile(map[string][2]int{"internal/a": {10, 8}}))
	base := floorsFile(t, d, "base.txt", map[string]string{"internal/a": "80.0", "internal/gone": "60.0"})
	fl := floorsFile(t, d, "f.txt", map[string]string{"internal/a": "79.5"})
	if code, _ := do("-profile", prof, "-floors", fl, "-base", base); code != 1 {
		t.Fatal("without the label the lowering must fail")
	}
	if code, out := doEnv(map[string]string{"COVERAGE_LOWER_OK": "1"}, "-profile", prof, "-floors", fl, "-base", base); code != 0 {
		t.Fatalf("COVERAGE_LOWER_OK=1 must allow, got %d %q", code, out)
	}
	// The label waives the base comparison only, never the measured check.
	fl = floorsFile(t, d, "f.txt", map[string]string{"internal/a": "85.0"})
	if code, _ := doEnv(map[string]string{"COVERAGE_LOWER_OK": "1"}, "-profile", prof, "-floors", fl, "-base", base); code != 1 {
		t.Fatal("a package below its floor must still fail with the label")
	}
}

func TestMissingBaseFileIsSkipped(t *testing.T) {
	d := t.TempDir()
	prof := write(t, d, "c.out", profile(map[string][2]int{"internal/a": {10, 8}}))
	fl := floorsFile(t, d, "f.txt", map[string]string{"internal/a": "80.0"})
	if code, out := do("-profile", prof, "-floors", fl, "-base", filepath.Join(d, "nope.txt")); code != 0 {
		t.Fatalf("no base copy (first introduction) must pass, got %d %q", code, out)
	}
}

func summary(t *testing.T, dir string, files map[string][2]int) string {
	t.Helper()
	var parts []string
	for name, tc := range files {
		parts = append(parts, fmt.Sprintf(`%q: {"lines": {"total": %d, "covered": %d}}`, "/src/web/src/"+name, tc[0], tc[1]))
	}
	parts = append(parts, `"total": {"lines": {"total": 1, "covered": 1}}`)
	return write(t, dir, "coverage-summary.json", "{"+strings.Join(parts, ",")+"}")
}

func webFloors(t *testing.T, dir, name, body string) string {
	return write(t, dir, name, body)
}

func TestWebLoweredFloorFails(t *testing.T) {
	d := t.TempDir()
	sum := summary(t, d, map[string][2]int{"accounts/a.ts": {100, 92}, "accounts/b.ts": {100, 92}, "shell/s.ts": {10, 10}})
	base := webFloors(t, d, "base.json", `{"src/accounts": 92, "src/shell": 100}`)
	fl := webFloors(t, d, "f.json", `{"src/accounts": 90, "src/shell": 100}`)
	code, out := do("-web", "-summary", sum, "-floors", fl, "-base", base)
	if code != 1 || !strings.Contains(out, "src/accounts: floor lowered from 92% to 90%") {
		t.Fatalf("want lowered failure, got %d %q", code, out)
	}
	fl = webFloors(t, d, "f.json", `{"src/shell": 100}`)
	code, out = do("-web", "-summary", sum, "-floors", fl, "-base", base)
	if code != 1 || !strings.Contains(out, "src/accounts: floor removed") {
		t.Fatalf("want removed failure, got %d %q", code, out)
	}
	if code, out := doEnv(map[string]string{"COVERAGE_LOWER_OK": "1"}, "-web", "-summary", sum, "-floors", fl, "-base", base); code == 0 || !strings.Contains(out, "src/accounts has no floor") {
		t.Fatalf("the label waives the base check only, got %d %q", code, out)
	}
}

func TestWebMissingRaiseFails(t *testing.T) {
	d := t.TempDir()
	sum := summary(t, d, map[string][2]int{"accounts/a.ts": {100, 95}, "approvals/x.ts": {100, 50}})
	fl := webFloors(t, d, "f.json", `{"src/accounts": 93, "src/approvals": 50}`)
	code, out := do("-web", "-summary", sum, "-floors", fl)
	if code != 1 || !strings.Contains(out, "src/accounts is 95%") || !strings.Contains(out, "make web-cover-update") {
		t.Fatalf("want missing-raise failure, got %d %q", code, out)
	}
	if code, out := do("-web", "-summary", sum, "-floors", fl, "-update"); code != 0 {
		t.Fatalf("update: %d %q", code, out)
	}
	if code, out := do("-web", "-summary", sum, "-floors", fl); code != 0 {
		t.Fatalf("recorded rise must pass, got %d %q", code, out)
	}
	fl2 := webFloors(t, d, "g.json", `{"src/accounts": 96, "src/approvals": 50}`)
	if code, out := do("-web", "-summary", sum, "-floors", fl2); code != 1 || !strings.Contains(out, "below its floor 96%") {
		t.Fatalf("want below-floor failure, got %d %q", code, out)
	}
}

func TestWebNewDirectoryNeedsFloor(t *testing.T) {
	d := t.TempDir()
	sum := summary(t, d, map[string][2]int{"accounts/a.ts": {10, 10}, "newdir/n.ts": {10, 10}, "main.tsx": {10, 0}})
	fl := webFloors(t, d, "f.json", `{"src/accounts": 100}`)
	code, out := do("-web", "-summary", sum, "-floors", fl)
	if code != 1 || !strings.Contains(out, "src/newdir has no floor") || strings.Contains(out, "main") {
		t.Fatalf("got %d %q", code, out)
	}
}

func TestHeaderMarginWidensRiseRoom(t *testing.T) {
	d := t.TempDir()
	prof := write(t, d, "c.out", profile(map[string][2]int{"internal/flaky": {100, 100}}))
	fl := floorsFile(t, d, "f.txt", map[string]string{"internal/flaky": "97.0"})
	if code, _ := do("-profile", prof, "-floors", fl); code != 1 {
		t.Fatal("3 points above a floor must fail by default")
	}
	body, _ := os.ReadFile(fl)
	write(t, d, "f.txt", strings.Replace(string(body), "# exclude: *test", "# exclude: *test\n# margin: flaky 3.0", 1))
	if code, out := do("-profile", prof, "-floors", fl); code != 0 {
		t.Fatalf("a margin line must allow it, got %d %q", code, out)
	}
	// The margin never excuses a drop below the floor.
	low := write(t, d, "low.out", profile(map[string][2]int{"internal/flaky": {100, 96}}))
	if code, _ := do("-profile", low, "-floors", fl); code != 1 {
		t.Fatal("below the floor must still fail")
	}
}
