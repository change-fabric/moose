// Package accountspage names the moose accounts page in tool text, as a link
// when the server knows its public origin.
package accountspage

import (
	"strings"

	"github.com/change-fabric/moose/internal/accounts/connect"
)

// URL is the accounts page on the public origin base, or "" when base is
// empty (local development without a public origin).
func URL(base string) string {
	if base == "" {
		return ""
	}
	return strings.TrimRight(base, "/") + connect.PagePath
}

// At places the page in a sentence: "at <url>" when url is set, otherwise
// "on the moose accounts page".
func At(url string) string {
	if url == "" {
		return "on the moose accounts page"
	}
	return "at " + url
}
