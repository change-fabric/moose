// Package secheaders sets the response headers every moose HTTP surface shares.
package secheaders

import "net/http"

// HSTSValue tells browsers to reach the host and its subdomains over HTTPS
// only, for a year. Preload is left off on purpose.
const HSTSValue = "max-age=31536000; includeSubDomains"

// HSTS sets Strict-Transport-Security on every response from next.
func HSTS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Strict-Transport-Security", HSTSValue)
		next.ServeHTTP(w, r)
	})
}
