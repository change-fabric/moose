package graph

import (
	"fmt"
	"strings"
	"time"

	"github.com/change-fabric/moose/internal/email/provider"
)

// Compiled is a neutral Query rendered for Graph. Exactly one of Search and
// Filter drives the request: Search (KQL) when the query has free text or a
// recipient, Filter (OData) otherwise. OrderBy is set only with Filter, because $search
// results come back ranked by Graph and cannot be re-ordered.
type Compiled struct {
	// Search is the KQL string, without the outer quotes $search needs.
	Search string
	// Filter is the OData $filter expression.
	Filter string
	// OrderBy is the $orderby expression, empty with Search.
	OrderBy string
}

// CompileQuery turns a neutral Query into Graph syntax (DialectGraph). Mailbox,
// Limit and Cursor are not part of it: Mailbox picks the request path, and the
// caller applies the page parameters.
//
// Every user value is cleaned of quotes, backslashes and control characters and
// then emitted as one quoted phrase (KQL) or one quoted literal (OData), so
// input such as `x OR from:anyone` cannot add operators.
//
// Text and To both force KQL. Graph answers ErrorInvalidUrlQueryFilter to a
// lambda over toRecipients on messages, so a recipient can only be matched with
// the KQL to: property. On that path From, Subject, the date bounds and
// HasAttachment ride along as KQL properties. Unread cannot: whether $search
// and $filter combine is an UNVERIFIED spike row (docs/microsoft-graph-spike.md,
// "search-filter"), so Unread together with Text or To is refused with
// ErrInvalidQuery rather than guessed at or silently post-filtered into short
// pages.
//
// KQL received bounds are whole UTC days: After rounds down and Before rounds
// up to an exclusive day, so Graph returns a superset and Client.Search keeps
// only hits inside the exact bounds. A page can then be short. KQL to: matches
// an address, a name or a part of either; Search narrows that only for ToExact.
//
// Without Text or To everything compiles to $filter. Exchange rejects a filter whose
// sort property is not first (InefficientFilter), so the filter always opens
// with a receivedDateTime bound, the real After when given or the epoch.
func CompileQuery(q provider.Query) (Compiled, error) {
	text, to := clean(q.Text), clean(q.To)
	// A bare sender name (no "@") can never equal an address in $filter, so it
	// takes the KQL path, where from: matches display name and address.
	bareFrom := clean(q.From) != "" && !strings.Contains(q.From, "@")
	if text != "" || to != "" || bareFrom {
		if q.Unread {
			return Compiled{}, fmt.Errorf("%w: unread cannot be combined with a text or to search on Microsoft accounts", provider.ErrInvalidQuery)
		}
		var terms []string
		add := func(op, v string) {
			if v = clean(v); v != "" {
				terms = append(terms, op+`"`+v+`"`)
			}
		}
		if text != "" {
			terms = append(terms, `"`+text+`"`)
		}
		add("from:", q.From)
		add("to:", q.To)
		add("subject:", q.Subject)
		if !q.After.IsZero() {
			terms = append(terms, "received>="+q.After.UTC().Format("2006-01-02"))
		}
		if !q.Before.IsZero() {
			// Exclusive, rounded up to a whole day; Search drops what the
			// rounding lets through.
			day := q.Before.UTC().Truncate(24 * time.Hour)
			if day.Before(q.Before) {
				day = day.AddDate(0, 0, 1)
			}
			terms = append(terms, "received<"+day.Format("2006-01-02"))
		}
		if q.HasAttachment {
			terms = append(terms, "hasattachment:true")
		}
		return Compiled{Search: strings.Join(terms, " ")}, nil
	}

	after := "1970-01-01T00:00:00Z"
	if !q.After.IsZero() {
		after = q.After.UTC().Format(time.RFC3339)
	}
	clauses := []string{"receivedDateTime ge " + after}
	if !q.Before.IsZero() {
		clauses = append(clauses, "receivedDateTime lt "+q.Before.UTC().Format(time.RFC3339))
	}
	if v := clean(q.From); v != "" {
		clauses = append(clauses, "from/emailAddress/address eq "+odataString(v))
	}
	if v := clean(q.Subject); v != "" {
		clauses = append(clauses, "contains(subject,"+odataString(v)+")")
	}
	if q.HasAttachment {
		clauses = append(clauses, "hasAttachments eq true")
	}
	if q.Unread {
		clauses = append(clauses, "isRead eq false")
	}
	return Compiled{Filter: strings.Join(clauses, " and "), OrderBy: "receivedDateTime desc"}, nil
}

// odataString renders v (already cleaned) as an OData string literal.
func odataString(v string) string { return "'" + strings.ReplaceAll(v, "'", "''") + "'" }

// clean drops characters that could end a quoted phrase and collapses whitespace.
func clean(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == '"' || r == '\\' {
			return -1
		}
		if r < ' ' || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}
