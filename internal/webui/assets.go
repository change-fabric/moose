package webui

import (
	"embed"
	"encoding/json"
	"errors"
	"html"
	"io/fs"
	"net/http"
	"path"
	"sort"
	"strconv"
	"strings"
)

// app is the built web bundle (web/, built by make web-build in the pinned node
// image and committed). Production never runs Node: these bytes are all it
// serves. Layout:
//
//	app/manifest.json        the current build's Vite manifest
//	app/assets/NAME          hashed files, each with a NAME.gz sibling
//	app/prev/manifest.json   the previous release's manifest (make web-prev)
//	app/prev/assets/NAME     the previous release's files
//
// The previous release stays embedded so a tab opened before a deploy still
// finds the hashed files it was told about.
//
//go:embed all:app
var appFS embed.FS

// ShellCSP is the policy on the shell page: same-origin scripts and styles
// only (no inline anything), data: images, same-origin fetches.
const ShellCSP = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

// ShellCSPWithFormActions is ShellCSP with form-action widened from 'self' to
// 'self' plus the given origins. A page whose forms post to itself and are
// answered with a redirect to another origin needs this: Chrome applies
// form-action to the redirect.
func ShellCSPWithFormActions(origins ...string) string {
	if len(origins) == 0 {
		return ShellCSP
	}
	return strings.Replace(ShellCSP, "form-action 'self'", "form-action 'self' "+strings.Join(origins, " "), 1)
}

// Manifest is the part of a Vite manifest the server reads.
type Manifest map[string]ManifestEntry

// ManifestEntry is one manifest record.
type ManifestEntry struct {
	File    string   `json:"file"`
	IsEntry bool     `json:"isEntry"`
	CSS     []string `json:"css"`
	Imports []string `json:"imports"`
	Assets  []string `json:"assets"`
}

// Files lists every file the manifest names (entry, imports, css), without
// duplicates.
func (m Manifest) Files() []string {
	seen := map[string]bool{}
	var out []string
	add := func(f string) {
		if f != "" && !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	for _, e := range m {
		add(e.File)
		for _, c := range e.CSS {
			add(c)
		}
		for _, a := range e.Assets {
			add(a)
		}
	}
	sort.Strings(out)
	return out
}

// entry returns the entry chunk and everything it loads up front.
func (m Manifest) entry() (script string, css, preload []string, err error) {
	seen := map[string]bool{}
	var walk func(key string)
	walk = func(key string) {
		if seen[key] {
			return
		}
		seen[key] = true
		e, ok := m[key]
		if !ok {
			return
		}
		css = append(css, e.CSS...)
		for _, i := range e.Imports {
			if ie, ok := m[i]; ok {
				preload = append(preload, ie.File)
			}
			walk(i)
		}
	}
	for key, e := range m {
		if e.IsEntry {
			if script != "" {
				return "", nil, nil, errors.New("webui: manifest has more than one entry")
			}
			script = e.File
			walk(key)
		}
	}
	if script == "" {
		return "", nil, nil, errors.New("webui: manifest has no entry")
	}
	return script, css, preload, nil
}

// Bundle is one embedded build and the one before it.
type Bundle struct {
	fsys    fs.FS
	Current Manifest
	Prev    Manifest // empty before the first release
}

// Embedded opens the committed bundle.
func Embedded() (*Bundle, error) {
	sub, err := fs.Sub(appFS, "app")
	if err != nil {
		return nil, err
	}
	return OpenBundle(sub)
}

// OpenBundle reads manifest.json and, when present, prev/manifest.json from fsys.
func OpenBundle(fsys fs.FS) (*Bundle, error) {
	cur, err := readManifest(fsys, "manifest.json")
	if err != nil {
		return nil, err
	}
	b := &Bundle{fsys: fsys, Current: cur}
	if prev, err := readManifest(fsys, "prev/manifest.json"); err == nil {
		b.Prev = prev
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	return b, nil
}

func readManifest(fsys fs.FS, name string) (Manifest, error) {
	raw, err := fs.ReadFile(fsys, name)
	if err != nil {
		return nil, err
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, errors.New("webui: " + name + ": " + err.Error())
	}
	return m, nil
}

// asset finds a shipped file by its URL name, current build first. Only names
// a manifest lists are served, so manifest.json, the .gz siblings and anything
// stray stay unreachable.
func (b *Bundle) asset(name string) (dir string, ok bool) {
	if name == "" || strings.ContainsAny(name, "/\\") || name != path.Base(name) {
		return "", false
	}
	want := "assets/" + name
	for _, f := range b.Current.Files() {
		if f == want {
			return "", true
		}
	}
	for _, f := range b.Prev.Files() {
		if f == want {
			return "prev/", true
		}
	}
	return "", false
}

var contentTypes = map[string]string{
	".js":    "text/javascript; charset=utf-8",
	".mjs":   "text/javascript; charset=utf-8",
	".css":   "text/css; charset=utf-8",
	".svg":   "image/svg+xml",
	".png":   "image/png",
	".woff2": "font/woff2",
	".json":  "application/json",
	".map":   "application/json",
}

// acceptsGzip reports whether an Accept-Encoding header allows gzip: named
// with a non-zero q, or covered by a non-zero "*" with gzip not refused.
func acceptsGzip(header string) bool {
	star, gzip := -1.0, -1.0
	for _, part := range strings.Split(header, ",") {
		name, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		q := 1.0
		if k, v, ok := strings.Cut(strings.TrimSpace(params), "="); ok && strings.EqualFold(strings.TrimSpace(k), "q") {
			if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
				q = f
			} else {
				q = 0
			}
		}
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "gzip", "x-gzip":
			gzip = q
		case "*":
			star = q
		}
	}
	if gzip >= 0 {
		return gzip > 0
	}
	return star > 0
}

// Assets serves GET /assets/{name}. The hash is in the name, so a file never
// changes under its URL: immutable for a year. The gzip sibling is sent when
// the client accepts gzip, the identity bytes otherwise, and Vary:
// Accept-Encoding is always set so a shared cache keeps the two apart.
func (b *Bundle) Assets() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			h.Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		name := r.PathValue("name")
		dir, ok := b.asset(name)
		if !ok {
			h.Set("Cache-Control", "no-store")
			http.NotFound(w, r)
			return
		}
		file := dir + "assets/" + name
		useGzip := acceptsGzip(r.Header.Get("Accept-Encoding"))
		body, err := fs.ReadFile(b.fsys, file)
		if useGzip {
			body, err = fs.ReadFile(b.fsys, file+".gz")
		}
		if err != nil {
			h.Set("Cache-Control", "no-store")
			http.NotFound(w, r)
			return
		}
		ct := contentTypes[strings.ToLower(path.Ext(name))]
		if ct == "" {
			ct = "application/octet-stream"
		}
		h.Set("Content-Type", ct)
		h.Set("Vary", "Accept-Encoding")
		h.Set("Cache-Control", "public, max-age=31536000, immutable")
		if useGzip {
			h.Set("Content-Encoding", "gzip")
		}
		h.Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = w.Write(body)
		}
	})
}

// Shell serves the HTML page that loads the bundle. It is built from the
// manifest, never cached, and sent under ShellCSP.
func (b *Bundle) Shell() (http.Handler, error) { return b.ShellWithCSP(ShellCSP) }

// ShellWithCSP is Shell under a policy the caller built from ShellCSP.
func (b *Bundle) ShellWithCSP(csp string) (http.Handler, error) {
	script, css, preload, err := b.Current.entry()
	if err != nil {
		return nil, err
	}
	var p strings.Builder
	p.WriteString("<!doctype html>\n<html lang=\"en\">\n<head>\n<meta charset=\"utf-8\">\n")
	p.WriteString("<meta name=\"viewport\" content=\"width=device-width, initial-scale=1, viewport-fit=cover\">\n")
	p.WriteString("<meta name=\"color-scheme\" content=\"light dark\">\n<title>moose</title>\n")
	for _, c := range css {
		p.WriteString("<link rel=\"stylesheet\" href=\"/" + html.EscapeString(c) + "\">\n")
	}
	for _, f := range preload {
		p.WriteString("<link rel=\"modulepreload\" href=\"/" + html.EscapeString(f) + "\">\n")
	}
	p.WriteString("<script type=\"module\" src=\"/" + html.EscapeString(script) + "\"></script>\n")
	p.WriteString("</head>\n<body>\n<div id=\"root\"></div>\n</body>\n</html>\n")
	page := []byte(p.String())
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Cache-Control", "no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Content-Security-Policy", csp)
		_, _ = w.Write(page)
	}), nil
}
