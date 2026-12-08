package webui

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/aws/aws-lambda-go/events"
	"github.com/awslabs/aws-lambda-go-api-proxy/httpadapter"
)

func embedded(t *testing.T) *Bundle {
	t.Helper()
	b, err := Embedded()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func assetMux(b *Bundle) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /assets/{name}", b.Assets())
	return mux
}

func get(h http.Handler, target string, hdr map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, target, nil)
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func gunzip(t *testing.T, b []byte) []byte {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// firstScript is the entry script's file name under assets/.
func firstScript(t *testing.T, b *Bundle) string {
	t.Helper()
	script, _, _, err := b.Current.entry()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimPrefix(script, "assets/")
}

// Nothing in the serving path needs Node: with an empty PATH the committed bytes
// still come back, every referenced file is present, and each gzip sibling
// decompresses to the identity file.
func TestEmbeddedAssetsServedWithoutNode(t *testing.T) {
	t.Setenv("PATH", "")
	b := embedded(t)
	h := assetMux(b)
	files := b.Current.Files()
	if len(files) < 2 {
		t.Fatalf("current manifest lists %v; want a script and a stylesheet", files)
	}
	for _, f := range files {
		name := strings.TrimPrefix(f, "assets/")
		w := get(h, "/assets/"+name, nil)
		if w.Code != http.StatusOK || w.Body.Len() == 0 {
			t.Errorf("%s: status %d, %d bytes", name, w.Code, w.Body.Len())
		}
		raw, err := fs.ReadFile(b.fsys, f)
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		zipped, err := fs.ReadFile(b.fsys, f+".gz")
		if err != nil {
			t.Fatalf("%s has no gzip sibling: %v", f, err)
		}
		if !bytes.Equal(gunzip(t, zipped), raw) {
			t.Errorf("%s.gz does not decompress to %s", f, f)
		}
	}
}

// Every file under assets/ is named by a manifest; a stray file would be dead
// weight in the binary (and unreachable).
func TestNoOrphanAssets(t *testing.T) {
	b := embedded(t)
	listed := map[string]bool{}
	for _, f := range b.Current.Files() {
		listed[f] = true
		listed[f+".gz"] = true
	}
	entries, err := fs.ReadDir(b.fsys, "assets")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !listed["assets/"+e.Name()] {
			t.Errorf("assets/%s is not named by manifest.json", e.Name())
		}
	}
}

func TestAssetGzipThroughHTTPAdapter(t *testing.T) {
	b := embedded(t)
	proxy := httpadapter.NewV2(assetMux(b))
	name := firstScript(t, b)
	raw, err := fs.ReadFile(b.fsys, "assets/"+name)
	if err != nil {
		t.Fatal(err)
	}
	call := func(enc string) events.APIGatewayV2HTTPResponse {
		req := events.APIGatewayV2HTTPRequest{
			Version: "2.0", RawPath: "/assets/" + name,
			Headers: map[string]string{"host": "moose.example.org"},
			RequestContext: events.APIGatewayV2HTTPRequestContext{
				DomainName: "moose.example.org",
				HTTP:       events.APIGatewayV2HTTPRequestContextHTTPDescription{Method: "GET", Path: "/assets/" + name, Protocol: "HTTP/1.1"},
			},
		}
		if enc != "" {
			req.Headers["accept-encoding"] = enc
		}
		resp, err := proxy.ProxyWithContext(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	z := call("gzip, deflate, br")
	if z.StatusCode != 200 || z.Headers["Content-Encoding"] != "gzip" {
		t.Fatalf("gzip request: status %d, headers %v", z.StatusCode, z.Headers)
	}
	if !z.IsBase64Encoded {
		t.Fatal("a gzip body must be base64 encoded in the API Gateway response")
	}
	body, err := base64.StdEncoding.DecodeString(z.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gunzip(t, body), raw) {
		t.Error("decompressed bytes differ from the source file")
	}
	if !strings.Contains(z.Headers["Vary"], "Accept-Encoding") {
		t.Errorf("Vary = %q", z.Headers["Vary"])
	}

	id := call("")
	if id.StatusCode != 200 || id.Headers["Content-Encoding"] != "" {
		t.Fatalf("identity request: status %d, headers %v", id.StatusCode, id.Headers)
	}
	got := []byte(id.Body)
	if id.IsBase64Encoded {
		if got, err = base64.StdEncoding.DecodeString(id.Body); err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(got, raw) {
		t.Error("identity bytes differ from the source file")
	}
}

func TestAssetEncodingNegotiation(t *testing.T) {
	b := embedded(t)
	h := assetMux(b)
	name := firstScript(t, b)
	raw, _ := fs.ReadFile(b.fsys, "assets/"+name)
	cases := []struct {
		name, accept string
		gzip         bool
	}{
		{"gzip accepted", "gzip, deflate, br", true},
		{"only gzip", "gzip", true},
		{"gzip with q", "br;q=1.0, gzip;q=0.5", true},
		{"wildcard", "*", true},
		{"gzip refused", "gzip;q=0", false},
		{"wildcard refused", "*;q=0", false},
		{"gzip refused beside wildcard", "gzip;q=0, *", false},
		{"other encodings only", "br, deflate", false},
		{"header absent", "", false},
		{"garbage q", "gzip;q=banana", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hdr := map[string]string{}
			if tc.accept != "" {
				hdr["Accept-Encoding"] = tc.accept
			}
			w := get(h, "/assets/"+name, hdr)
			if w.Code != 200 {
				t.Fatalf("status %d", w.Code)
			}
			if got := w.Header().Get("Vary"); got != "Accept-Encoding" {
				t.Errorf("Vary = %q, want Accept-Encoding", got)
			}
			if tc.gzip {
				if w.Header().Get("Content-Encoding") != "gzip" {
					t.Fatalf("Content-Encoding = %q, want gzip", w.Header().Get("Content-Encoding"))
				}
				if !bytes.Equal(gunzip(t, w.Body.Bytes()), raw) {
					t.Error("gzip body does not decode to the source")
				}
			} else {
				if enc := w.Header().Get("Content-Encoding"); enc != "" {
					t.Fatalf("Content-Encoding = %q, want none", enc)
				}
				if !bytes.Equal(w.Body.Bytes(), raw) {
					t.Error("identity body differs from the source")
				}
			}
			if w.Header().Get("Content-Length") == "" {
				t.Error("no Content-Length")
			}
		})
	}
}

func TestImmutableCacheOnHashedAssets(t *testing.T) {
	b := embedded(t)
	h := assetMux(b)
	for _, f := range b.Current.Files() {
		w := get(h, "/assets/"+strings.TrimPrefix(f, "assets/"), nil)
		if got := w.Header().Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
			t.Errorf("%s: Cache-Control = %q", f, got)
		}
		if w.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: no nosniff", f)
		}
	}
	js := get(h, "/assets/"+firstScript(t, b), nil)
	if ct := js.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/javascript") {
		t.Errorf("script Content-Type = %q", ct)
	}
}

// Only manifest-named files are served: never the manifest, a gzip sibling,
// a path walk or an unknown name.
func TestAssetsRefuseUnlistedNames(t *testing.T) {
	b := embedded(t)
	h := assetMux(b)
	name := firstScript(t, b)
	for _, target := range []string{
		"/assets/manifest.json", "/assets/" + name + ".gz", "/assets/nope.js",
		"/assets/..%2fmanifest.json", "/assets/prev", "/assets/%2e%2e",
	} {
		if w := get(h, target, nil); w.Code != http.StatusNotFound && w.Code != http.StatusMovedPermanently {
			t.Errorf("%s: status %d, want 404", target, w.Code)
		}
	}
	r := httptest.NewRequest(http.MethodPost, "/assets/"+name, nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST: status %d, want 405", w.Code)
	}
}

// The previous release's files are served from prev/, and the current build wins
// when both hold the same name.
func TestPreviousReleaseAssetsStayServed(t *testing.T) {
	gz := func(s string) []byte {
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		_, _ = zw.Write([]byte(s))
		_ = zw.Close()
		return buf.Bytes()
	}
	manifest := func(js string) []byte {
		return []byte(`{"index.html":{"file":"assets/` + js + `","isEntry":true,"css":["assets/s-1.css"]}}`)
	}
	fsys := fstest.MapFS{
		"manifest.json":           {Data: manifest("new-2.js")},
		"assets/new-2.js":         {Data: []byte("new")},
		"assets/new-2.js.gz":      {Data: gz("new")},
		"assets/s-1.css":          {Data: []byte("css")},
		"assets/s-1.css.gz":       {Data: gz("css")},
		"prev/manifest.json":      {Data: manifest("old-1.js")},
		"prev/assets/old-1.js":    {Data: []byte("old")},
		"prev/assets/old-1.js.gz": {Data: gz("old")},
		"prev/assets/s-1.css":     {Data: []byte("stale css")},
		"prev/assets/s-1.css.gz":  {Data: gz("stale css")},
	}
	b, err := OpenBundle(fsys)
	if err != nil {
		t.Fatal(err)
	}
	h := assetMux(b)
	if w := get(h, "/assets/old-1.js", nil); w.Code != 200 || w.Body.String() != "old" {
		t.Errorf("previous script: %d %q", w.Code, w.Body.String())
	}
	if w := get(h, "/assets/old-1.js", map[string]string{"Accept-Encoding": "gzip"}); w.Code != 200 || string(gunzip(t, w.Body.Bytes())) != "old" {
		t.Errorf("previous script gzip: %d", w.Code)
	}
	if w := get(h, "/assets/s-1.css", nil); w.Body.String() != "css" {
		t.Errorf("shared name served %q, want the current build's bytes", w.Body.String())
	}
	// No previous release: still opens, and the old name is a 404.
	delete(fsys, "prev/manifest.json")
	b2, err := OpenBundle(fsys)
	if err != nil {
		t.Fatal(err)
	}
	if w := get(assetMux(b2), "/assets/old-1.js", nil); w.Code != 404 {
		t.Errorf("without prev manifest: status %d, want 404", w.Code)
	}
}

func TestShellCSP(t *testing.T) {
	b := embedded(t)
	sh, err := b.Shell()
	if err != nil {
		t.Fatal(err)
	}
	w := get(sh, "/connect/google", nil)
	if w.Code != 200 {
		t.Fatalf("status %d", w.Code)
	}
	hd := w.Header()
	if hd.Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", hd.Get("Cache-Control"))
	}
	const want = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"
	if got := hd.Get("Content-Security-Policy"); got != want {
		t.Errorf("CSP = %q", got)
	}
	page := w.Body.String()
	script, _, _, _ := b.Current.entry()
	if !strings.Contains(page, `<script type="module" src="/`+script+`"></script>`) {
		t.Errorf("page does not load %s:\n%s", script, page)
	}
	for _, bad := range []string{"<style", "style=", " onclick=", "<script>", "unsafe-inline"} {
		if strings.Contains(page, bad) || strings.Contains(hd.Get("Content-Security-Policy"), bad) {
			t.Errorf("shell has %q, which the CSP would block", bad)
		}
	}
	if !strings.Contains(page, `<div id="root"></div>`) {
		t.Error("no mount point")
	}
}

// The shell and the assets know nothing about a mail provider: the bundle is
// the same for a Google-only deployment and one with Microsoft enabled.
func TestBundleIsProviderNeutral(t *testing.T) {
	b := embedded(t)
	sh, err := b.Shell()
	if err != nil {
		t.Fatal(err)
	}
	page := strings.ToLower(get(sh, "/", nil).Body.String())
	for _, name := range []string{"google", "microsoft", "gmail", "proton"} {
		if strings.Contains(page, name) {
			t.Errorf("the shell page mentions %q", name)
		}
	}
}

func TestAcceptsGzip(t *testing.T) {
	for in, want := range map[string]bool{
		"": false, "gzip": true, "GZIP": true, "x-gzip": true, "identity": false,
		"gzip;q=0.0": false, "gzip; q=0.1": true, "*;q=0.5": true, "br, *;q=0": false,
	} {
		if got := acceptsGzip(in); got != want {
			t.Errorf("acceptsGzip(%q) = %v, want %v", in, got, want)
		}
	}
}
