package secheaders

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHSTSOnEveryResponse(t *testing.T) {
	h := HSTS(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/missing" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	for _, p := range []string{"/", "/missing"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", p, nil))
		if got := rec.Header().Get("Strict-Transport-Security"); got != HSTSValue {
			t.Errorf("%s: Strict-Transport-Security %q", p, got)
		}
	}
}
