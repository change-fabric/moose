// Command coverfloor is the coverage ratchet. It reads Go coverprofiles (or a
// vitest json-summary with -web), compares per-package (per-directory for web)
// coverage with a committed floors file, and exits 1 on any of:
//
//   - a package below its floor,
//   - a package with no floor ("add a floor"),
//   - a package more than the allowed margin above its floor (the rise must be
//     recorded with -update),
//   - with -base, a floor lowered or removed against the base branch copy,
//     unless COVERAGE_LOWER_OK=1 (CI sets it for the coverage-floor-lower label).
//
// -update rewrites the floors file with current numbers and never lowers one.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
)

// Go floors are tenths of a percent, web floors whole percent.
const (
	goMargin  = 10 // one point
	webMargin = 1
)

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, os.Getenv))
}

func run(args []string, out, errw io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("coverfloor", flag.ContinueOnError)
	fs.SetOutput(errw)
	var profiles multi
	fs.Var(&profiles, "profile", "Go coverprofile (repeatable; profiles are merged)")
	floors := fs.String("floors", "", "floors file")
	update := fs.Bool("update", false, "rewrite the floors file with current numbers, never lowering")
	base := fs.String("base", "", "floors file from the base branch")
	web := fs.Bool("web", false, "check a vitest json-summary against a json floors file")
	summary := fs.String("summary", "", "vitest coverage-summary.json (with -web)")
	lowerOK := fs.Bool("lower-ok", false, "allow lowered or removed floors (same as COVERAGE_LOWER_OK=1)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *floors == "" {
		fmt.Fprintln(errw, "coverfloor: -floors is required")
		return 2
	}
	allow := *lowerOK || getenv("COVERAGE_LOWER_OK") == "1"

	var f format
	var measured map[string]int
	var err error
	if *web {
		f = webFormat{}
		if *summary == "" {
			fmt.Fprintln(errw, "coverfloor: -web needs -summary")
			return 2
		}
		measured, err = readWebSummary(*summary)
	} else {
		if len(profiles) == 0 {
			fmt.Fprintln(errw, "coverfloor: at least one -profile is required")
			return 2
		}
		measured, err = readProfiles(profiles, goExcluded(*floors))
	}
	if err != nil {
		fmt.Fprintln(errw, "coverfloor:", err)
		return 2
	}

	if !*web {
		_, header, _ := goFormat{}.load(*floors)
		f = goFormat{margins: parseMargins(header)}
	}
	cur, header, err := f.load(*floors)
	if err != nil && !(*update && errors.Is(err, os.ErrNotExist)) {
		fmt.Fprintln(errw, "coverfloor:", err)
		return 2
	}

	if *update {
		next := updateFloors(cur, measured)
		if err := f.save(*floors, header, next); err != nil {
			fmt.Fprintln(errw, "coverfloor:", err)
			return 2
		}
		fmt.Fprintf(out, "coverfloor: wrote %d floors to %s\n", len(next), *floors)
		return 0
	}

	var problems []string
	if *base != "" {
		if old, _, err := f.load(*base); err == nil {
			if !allow {
				problems = append(problems, compareBase(f, old, cur)...)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintln(errw, "coverfloor:", err)
			return 2
		}
	}
	problems = append(problems, checkFloors(f, cur, measured)...)
	if len(problems) > 0 {
		for _, p := range problems {
			fmt.Fprintln(errw, "coverfloor:", p)
		}
		return 1
	}
	fmt.Fprintf(out, "coverfloor: %d packages at or above their floors\n", len(measured))
	return 0
}

// format hides the unit difference between the Go and web floor files.
type format interface {
	load(file string) (floors map[string]int, header []string, err error)
	save(file string, header []string, floors map[string]int) error
	show(v int) string
	margin(name string) int
	updateCmd() string
}

func checkFloors(f format, floors, measured map[string]int) []string {
	var out []string
	for _, name := range sortedKeys(measured) {
		m := measured[name]
		fl, ok := floors[name]
		switch {
		case !ok:
			out = append(out, fmt.Sprintf("%s has no floor (measured %s): add a floor with %s", name, f.show(m), f.updateCmd()))
		case m < fl:
			out = append(out, fmt.Sprintf("%s is %s, below its floor %s", name, f.show(m), f.show(fl)))
		case m-fl > f.margin(name):
			out = append(out, fmt.Sprintf("%s is %s, above its floor %s by more than %s: raise the floor with %s", name, f.show(m), f.show(fl), f.show(f.margin(name)), f.updateCmd()))
		}
	}
	return out
}

func compareBase(f format, old, cur map[string]int) []string {
	var out []string
	for _, name := range sortedKeys(old) {
		n, ok := cur[name]
		switch {
		case !ok:
			out = append(out, fmt.Sprintf("%s: floor removed (base %s); needs the coverage-floor-lower label", name, f.show(old[name])))
		case n < old[name]:
			out = append(out, fmt.Sprintf("%s: floor lowered from %s to %s; needs the coverage-floor-lower label", name, f.show(old[name]), f.show(n)))
		}
	}
	return out
}

// updateFloors raises floors to the measured value and adds new packages. A
// floor present in the file never goes down, and never disappears.
func updateFloors(cur, measured map[string]int) map[string]int {
	next := map[string]int{}
	for k, v := range cur {
		next[k] = v
	}
	for k, m := range measured {
		if m > next[k] || !has(next, k) {
			next[k] = m
		}
	}
	return next
}

func has(m map[string]int, k string) bool { _, ok := m[k]; return ok }

func sortedKeys(m map[string]int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// ---- Go ----

type goFormat struct{ margins map[string]int }

const defaultGoHeader = `# Per-package statement coverage floors, enforced by tools/coverfloor.
# Regenerate with make cover-update; a floor only ever goes up.
# Packages matching an exclude pattern (path.Match against the import path or
# its last element) are not ratcheted.
# exclude: *test
# exclude: */test/web/fixture
# A package whose coverage varies run to run may carry
# "# margin: <import path or last element> <points>" (default 1.0), the room
# above its floor before a missing raise fails.`

func (goFormat) show(v int) string { return fmt.Sprintf("%d.%d%%", v/10, v%10) }

func (goFormat) updateCmd() string { return "make cover-update" }

func (goFormat) load(file string) (map[string]int, []string, error) {
	fh, err := os.Open(file)
	if err != nil {
		return nil, nil, err
	}
	defer fh.Close()
	floors := map[string]int{}
	var header []string
	sc := bufio.NewScanner(fh)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#") {
			header = append(header, line)
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			return nil, nil, fmt.Errorf("%s: bad line %q", file, line)
		}
		t, err := parseTenths(fields[1])
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %v", file, err)
		}
		floors[fields[0]] = t
	}
	return floors, header, sc.Err()
}

func (goFormat) save(file string, header []string, floors map[string]int) error {
	if len(header) == 0 {
		header = strings.Split(defaultGoHeader, "\n")
	}
	var b strings.Builder
	for _, h := range header {
		b.WriteString(h + "\n")
	}
	for _, k := range sortedKeys(floors) {
		fmt.Fprintf(&b, "%s %d.%d\n", k, floors[k]/10, floors[k]%10)
	}
	return os.WriteFile(file, []byte(b.String()), 0o644)
}

func parseTenths(s string) (int, error) {
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f < 0 || f > 100 {
		return 0, fmt.Errorf("bad percentage %q", s)
	}
	return int(math.Round(f * 10)), nil
}

// margin is one point unless the header grants the package more room with
// "# margin: <import path or last element> <points>", for packages whose
// coverage varies from run to run (goroutine timing).
func (g goFormat) margin(name string) int {
	if m, ok := g.margins[name]; ok {
		return m
	}
	if m, ok := g.margins[path.Base(name)]; ok {
		return m
	}
	return goMargin
}

func parseMargins(header []string) map[string]int {
	out := map[string]int{}
	for _, h := range header {
		rest, ok := strings.CutPrefix(h, "# margin:")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) != 2 {
			continue
		}
		if t, err := parseTenths(fields[1]); err == nil {
			out[fields[0]] = t
		}
	}
	return out
}

// goExcluded reads the exclude patterns from the floors file header. A missing
// file falls back to the default header.
func goExcluded(floors string) func(string) bool {
	_, header, err := goFormat{}.load(floors)
	if err != nil || len(header) == 0 {
		header = strings.Split(defaultGoHeader, "\n")
	}
	var pats []string
	for _, h := range header {
		if rest, ok := strings.CutPrefix(h, "# exclude:"); ok {
			pats = append(pats, strings.TrimSpace(rest))
		}
	}
	return func(pkg string) bool {
		for _, p := range pats {
			if ok, _ := path.Match(p, pkg); ok {
				return true
			}
			if ok, _ := path.Match(p, path.Base(pkg)); ok {
				return true
			}
			if strings.HasPrefix(p, "*/") && strings.HasSuffix(pkg, p[1:]) {
				return true
			}
		}
		return false
	}
}

type block struct {
	pkg   string
	stmts int
	hit   bool
}

// readProfiles merges coverprofiles (a block counts as hit if any profile hit
// it) and returns tenths of a percent of statements per package, floored.
func readProfiles(files []string, excluded func(string) bool) (map[string]int, error) {
	blocks := map[string]*block{}
	for _, file := range files {
		fh, err := os.Open(file)
		if err != nil {
			return nil, err
		}
		sc := bufio.NewScanner(fh)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(line, "mode:") || strings.TrimSpace(line) == "" {
				continue
			}
			colon := strings.LastIndex(line, ":")
			if colon < 0 {
				fh.Close()
				return nil, fmt.Errorf("%s: bad line %q", file, line)
			}
			fileName, rest := line[:colon], strings.Fields(line[colon+1:])
			if len(rest) != 3 {
				fh.Close()
				return nil, fmt.Errorf("%s: bad line %q", file, line)
			}
			stmts, err1 := strconv.Atoi(rest[1])
			count, err2 := strconv.Atoi(rest[2])
			if err1 != nil || err2 != nil {
				fh.Close()
				return nil, fmt.Errorf("%s: bad line %q", file, line)
			}
			key := fileName + ":" + rest[0]
			b := blocks[key]
			if b == nil {
				b = &block{pkg: path.Dir(fileName), stmts: stmts}
				blocks[key] = b
			}
			if count > 0 {
				b.hit = true
			}
		}
		err = sc.Err()
		fh.Close()
		if err != nil {
			return nil, err
		}
	}
	total, covered := map[string]int{}, map[string]int{}
	for _, b := range blocks {
		if excluded(b.pkg) {
			continue
		}
		total[b.pkg] += b.stmts
		if b.hit {
			covered[b.pkg] += b.stmts
		}
	}
	out := map[string]int{}
	for pkg, t := range total {
		if t == 0 {
			continue
		}
		out[pkg] = covered[pkg] * 1000 / t
	}
	return out, nil
}

// ---- web ----

type webFormat struct{}

func (webFormat) show(v int) string { return fmt.Sprintf("%d%%", v) }
func (webFormat) margin(string) int { return webMargin }
func (webFormat) updateCmd() string { return "make web-cover-update" }

func (webFormat) load(file string) (map[string]int, []string, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, nil, err
	}
	var m map[string]int
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, nil, fmt.Errorf("%s: %v", file, err)
	}
	return m, nil, nil
}

func (webFormat) save(file string, _ []string, floors map[string]int) error {
	data, err := json.MarshalIndent(floors, "", "  ") // map keys marshal sorted
	if err != nil {
		return err
	}
	return os.WriteFile(file, append(data, '\n'), 0o644)
}

// readWebSummary groups a vitest json-summary by the first directory under the
// last "/src/" in each file path and returns whole-percent line coverage.
func readWebSummary(file string) (map[string]int, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var s map[string]struct {
		Lines struct{ Total, Covered int } `json:"lines"`
	}
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("%s: %v", file, err)
	}
	total, covered := map[string]int{}, map[string]int{}
	for name, v := range s {
		if name == "total" {
			continue
		}
		i := strings.LastIndex(name, "/src/")
		if i < 0 {
			continue
		}
		rel := name[i+len("/src/"):]
		dir, _, nested := strings.Cut(rel, "/")
		if !nested {
			continue // top-level files such as main.tsx are not ratcheted
		}
		key := "src/" + dir
		total[key] += v.Lines.Total
		covered[key] += v.Lines.Covered
	}
	out := map[string]int{}
	for k, t := range total {
		if t > 0 {
			out[k] = covered[k] * 100 / t
		}
	}
	return out, nil
}
