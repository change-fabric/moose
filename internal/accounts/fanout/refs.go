package fanout

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/change-fabric/moose/internal/accounts/store"
)

// Refs is an account reference argument: one string or a list of strings. Each
// is an account id, an exact address, "all", or "group:<tag>".
type Refs []string

// UnmarshalJSON accepts a string, a list of strings or null.
func (r *Refs) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	switch {
	case bytes.Equal(b, []byte("null")):
		*r = nil
		return nil
	case len(b) > 0 && b[0] == '"':
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*r = Refs{s}
		return nil
	}
	var list []string
	if err := json.Unmarshal(b, &list); err != nil {
		return fmt.Errorf("account must be a string or a list of strings")
	}
	*r = list
	return nil
}

// RefsSchema is the input schema for an account argument.
func RefsSchema(desc string) *jsonschema.Schema {
	return &jsonschema.Schema{
		Description: desc,
		AnyOf: []*jsonschema.Schema{
			{Type: "string"},
			{Type: "array", Items: &jsonschema.Schema{Type: "string"}},
		},
	}
}

const RefsHelp = "Account id or exact address, \"all\", \"group:<tag>\", or a list of those. Omit for every account."

// NotFoundError says an account reference matched nothing. Candidates lists
// the accounts the caller could have meant; the resolver never guesses.
type NotFoundError struct {
	Ref        string
	Candidates []string
}

func (e *NotFoundError) Error() string {
	msg := fmt.Sprintf("no account matches %q", e.Ref)
	if len(e.Candidates) > 0 {
		msg += "; candidates: " + strings.Join(e.Candidates, ", ")
	}
	return msg
}

// Resolve picks accounts by reference. No references, an empty one or "all"
// is every account. "group:<tag>" is every account carrying that tag
// (case-insensitive) and must match at least one. Anything else must be
// exactly one account's id or address (address compared case-insensitively).
// A list is the union of its items, in the owner's account order, each account
// once. It never guesses: a reference that matches nothing returns a
// NotFoundError listing every account as a candidate.
//
// Resolve does not look at status: callers decide what to do with accounts
// that need reauthorization.
func Resolve(all []store.Account, refs []string) ([]store.Account, error) {
	var want []string
	for _, r := range refs {
		if r = strings.TrimSpace(r); r != "" {
			want = append(want, r)
		}
	}
	if len(want) == 0 {
		return all, nil
	}
	picked := map[string]bool{}
	for _, ref := range want {
		if strings.EqualFold(ref, "all") {
			return all, nil
		}
		n := 0
		if tag, ok := strings.CutPrefix(strings.ToLower(ref), "group:"); ok {
			tag = strings.TrimSpace(tag)
			for _, a := range all {
				for _, g := range a.Groups {
					if strings.EqualFold(g, tag) && tag != "" {
						picked[a.ID] = true
						n++
						break
					}
				}
			}
		} else {
			for _, a := range all {
				if a.ID == ref || strings.EqualFold(a.Address, ref) {
					picked[a.ID] = true
					n++
				}
			}
		}
		if n == 0 {
			return nil, &NotFoundError{Ref: ref, Candidates: Candidates(all)}
		}
	}
	out := make([]store.Account, 0, len(picked))
	for _, a := range all {
		if picked[a.ID] {
			out = append(out, a)
		}
	}
	return out, nil
}

// ErrNameOne is ResolveOne refusing "all" or a group: a write names one account.
var ErrNameOne = errors.New("name exactly one account by id or address")

// AmbiguousError says an address names several accounts, as when one address
// backs a Proton mail account and a Google calendar account. Candidates lists
// each by id, provider and services so the caller can retry with an id.
type AmbiguousError struct {
	Ref        string
	Candidates []string
}

func (e *AmbiguousError) Error() string {
	return fmt.Sprintf("%q matches more than one account; name one by id: %s", e.Ref, strings.Join(e.Candidates, ", "))
}

// Describe is one account as a candidate line: address, id, provider, services.
func Describe(a store.Account) string {
	return fmt.Sprintf("%s (%s; %s; services: %s)", a.Address, a.ID, a.Provider, strings.Join(a.ServiceNames(), "+"))
}

// ResolveOne is Resolve for a write: exactly one account, never a guess. An
// address shared by several accounts is an AmbiguousError listing them.
func ResolveOne(all []store.Account, ref string) (store.Account, error) {
	if r := strings.ToLower(strings.TrimSpace(ref)); r == "all" || strings.HasPrefix(r, "group:") {
		return store.Account{}, ErrNameOne
	}
	picked, err := Resolve(all, []string{ref})
	if err != nil {
		return store.Account{}, err
	}
	switch len(picked) {
	case 1:
		return picked[0], nil
	case 0:
		return store.Account{}, &NotFoundError{Ref: ref, Candidates: Candidates(all)}
	}
	c := make([]string, len(picked))
	for i, a := range picked {
		c[i] = Describe(a)
	}
	sort.Strings(c)
	return store.Account{}, &AmbiguousError{Ref: ref, Candidates: c}
}

func Candidates(all []store.Account) []string {
	c := make([]string, 0, len(all))
	for _, a := range all {
		c = append(c, fmt.Sprintf("%s (%s)", a.Address, a.ID))
	}
	sort.Strings(c)
	return c
}
