package connect_test

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/change-fabric/moose/internal/accounts/connect"
	"github.com/change-fabric/moose/internal/accounts/connect/connecttest"
	"github.com/change-fabric/moose/internal/accounts/logo"
	"github.com/change-fabric/moose/internal/accounts/store"
)

const logoPath = "/connect/api/accounts/acct-custom/logo"

func picture(t *testing.T) []byte {
	t.Helper()
	m := image.NewNRGBA(image.Rect(0, 0, 40, 40))
	for i := range m.Pix {
		m.Pix[i] = 255
	}
	m.Set(20, 20, color.NRGBA{200, 0, 0, 255})
	var b bytes.Buffer
	if err := png.Encode(&b, m); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// upload PUTs raw bytes. The declared type is deliberately wrong: the server
// must go by the bytes.
func (r *apiRig) upload(path string, raw []byte, csrf string) (*http.Response, string) {
	r.t.Helper()
	req, _ := http.NewRequest("PUT", r.app.URL+path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "image/svg+xml")
	if csrf != "" {
		req.Header.Set(connect.CSRFHeader, csrf)
	}
	res, err := r.client.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res, string(b)
}

func TestLogoUploadServeReplaceRemove(t *testing.T) {
	r := newAPIRig(t, setGoogle, false)
	r.seedAll()
	if v := r.view("acct-custom"); v.Logo != "" {
		t.Fatalf("a new account has logo %q", v.Logo)
	}

	res, body := r.upload(logoPath, picture(t), r.token())
	r.wantStatus(res, http.StatusOK)
	first := r.view("acct-custom").Logo
	if first == "" || !strings.Contains(body, first) {
		t.Fatalf("logo %q is not in the answer %s", first, body)
	}
	if v := r.view("acct-sending"); v.Logo != "" {
		t.Errorf("another account got logo %q", v.Logo)
	}

	res, b := r.api("GET", logoPath+"/"+first, nil, nil)
	r.wantStatus(res, http.StatusOK)
	m, err := png.Decode(bytes.NewReader(b))
	if err != nil || m.Bounds().Dx() != logo.Side {
		t.Fatalf("served logo: %v, %v", m, err)
	}
	for k, want := range map[string]string{
		"Content-Type": "image/png", "X-Content-Type-Options": "nosniff", "Cache-Control": "no-store",
	} {
		if got := res.Header.Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	// The id names the picture of this account only.
	if res, _ := r.api("GET", "/connect/api/accounts/acct-sending/logo/"+first, nil, nil); res.StatusCode != http.StatusNotFound {
		t.Errorf("another account served the logo: %d", res.StatusCode)
	}

	res, _ = r.upload(logoPath, picture(t), r.token())
	r.wantStatus(res, http.StatusOK)
	second := r.view("acct-custom").Logo
	if second == first {
		t.Error("a replaced logo kept its id, so a browser would show the old one")
	}
	if res, _ := r.api("GET", logoPath+"/"+first, nil, nil); res.StatusCode != http.StatusNotFound {
		t.Errorf("the replaced logo: %d", res.StatusCode)
	}

	res, _ = r.mutate("DELETE", logoPath, nil)
	r.wantStatus(res, http.StatusOK)
	if v := r.view("acct-custom"); v.Logo != "" || v.Color.Hex != "#3a6ea5" {
		t.Errorf("after removal: logo %q color %s", v.Logo, v.Color.Hex)
	}
}

// An approval link opens without a session, so the picture does too, by its id.
// Nothing else about the account does.
func TestLogoIsServedByIDWithoutASession(t *testing.T) {
	r := newAPIRig(t, setGoogle, false)
	r.seedAll()
	res, _ := r.upload(logoPath, picture(t), r.token())
	r.wantStatus(res, http.StatusOK)
	id := r.view("acct-custom").Logo

	srv, err := connect.New(connect.Deps{
		Store: r.st, Seal: r.seal, Adapters: []connect.Adapter{connecttest.Google("pat@example.com")}, BaseURL: r.app.URL,
		Auth: connect.SessionAuth{Guard: r.guard}, Guard: r.guard, Owner: owner,
	})
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()
	for _, c := range []struct {
		method, path string
		status       int
	}{
		{"GET", logoPath + "/" + id, http.StatusOK},
		{"GET", logoPath + "/wrong", http.StatusNotFound},
		{"GET", "/connect/api/accounts/acct-sending/logo/" + id, http.StatusNotFound},
		{"GET", "/connect/api/accounts", http.StatusUnauthorized},
		{"PUT", logoPath, http.StatusUnauthorized},
		{"DELETE", logoPath, http.StatusUnauthorized},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(c.method, r.app.URL+c.path, nil))
		if rec.Code != c.status {
			t.Errorf("%s %s signed out: %d, want %d", c.method, c.path, rec.Code, c.status)
		}
		if c.status == http.StatusOK && (rec.Header().Get("Content-Type") != "image/png" || rec.Header().Get("Cache-Control") != "no-store" || len(rec.Result().Cookies()) != 0) {
			t.Errorf("headers of the served logo: %v", rec.Header())
		}
	}

	res, _ = r.mutate("DELETE", logoPath, nil)
	r.wantStatus(res, http.StatusOK)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", r.app.URL+logoPath+"/"+id, nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("a removed logo, signed out: %d, want 404", rec.Code)
	}
}

func TestLogoIsDeletedOnDisconnect(t *testing.T) {
	r := newAPIRig(t, setGoogle, false)
	r.seedAll()
	res, _ := r.upload(logoPath, picture(t), r.token())
	r.wantStatus(res, http.StatusOK)
	id := r.view("acct-custom").Logo
	res, _ = r.mutate("POST", "/connect/api/accounts/acct-custom/disconnect", map[string]string{"confirm": "studio@whitfield.example"})
	r.wantStatus(res, http.StatusOK)
	if got := r.stored("acct-custom"); got.Status != store.StatusDisconnected || got.LogoID != "" {
		t.Errorf("stored after disconnect: %s, logo %q", got.Status, got.LogoID)
	}
	if res, _ := r.api("GET", logoPath+"/"+id, nil, nil); res.StatusCode != http.StatusNotFound {
		t.Errorf("the logo outlived the account: %d", res.StatusCode)
	}
	if res, body := r.upload(logoPath, picture(t), r.token()); res.StatusCode != http.StatusConflict {
		t.Errorf("a disconnected account took a logo: %d %s", res.StatusCode, body)
	}
}

func TestLogoRefusals(t *testing.T) {
	r := newAPIRig(t, setGoogle, false)
	r.seedAll()
	tok := r.token()
	good := picture(t)
	corrupt := append([]byte{}, good...)
	corrupt[16] = 1 // the header's checksum no longer matches, so it cannot be read
	for _, c := range []struct {
		name, path string
		raw        []byte
		csrf       string
		status     int
		code       string
	}{
		{"no csrf", logoPath, good, "", http.StatusForbidden, "csrf"},
		{"no account", "/connect/api/accounts/nope/logo", good, tok, http.StatusNotFound, "not_found"},
		{"svg", logoPath, []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`), tok, http.StatusUnsupportedMediaType, "logo_type"},
		{"too many bytes", logoPath, append(append([]byte{}, good...), make([]byte, logo.MaxUpload)...), tok, http.StatusRequestEntityTooLarge, "logo_too_large"},
		{"broken", logoPath, corrupt, tok, http.StatusUnprocessableEntity, "logo_unreadable"},
		{"transparent", logoPath, blank(t, 20), tok, http.StatusUnprocessableEntity, "logo_blank"},
		{"too many pixels", logoPath, blank(t, logo.MaxSide+1), tok, http.StatusUnprocessableEntity, "logo_dimensions"},
	} {
		res, body := r.upload(c.path, c.raw, c.csrf)
		if res.StatusCode != c.status || !strings.Contains(body, `"code":"`+c.code+`"`) {
			t.Errorf("%s: %d %s, want %d %s", c.name, res.StatusCode, body, c.status, c.code)
		}
	}
	if res, _ := r.api("DELETE", logoPath, nil, nil); res.StatusCode != http.StatusForbidden {
		t.Errorf("removal without a token: %d", res.StatusCode)
	}
	if v := r.view("acct-custom"); v.Logo != "" {
		t.Errorf("a refused upload set logo %q", v.Logo)
	}

	r.client.Jar = nil
	if res, _ := r.api("GET", logoPath+"/x", nil, nil); res.StatusCode != http.StatusUnauthorized {
		t.Errorf("signed out: %d, want 401", res.StatusCode)
	}
}

// blank is a transparent picture, w wide and 1 high past the square case.
func blank(t *testing.T, w int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewNRGBA(image.Rect(0, 0, w, 1))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}
