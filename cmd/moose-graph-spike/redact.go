//go:build spike

package main

import (
	"fmt"
	"regexp"
	"strings"
)

const (
	userExample     = "user@example.com"
	attendeeExample = "attendee@example.com"
	otherExample    = "other@example.com"
	redactedName    = "Redacted Name"
	redactedText    = "[redacted]"
	// spikeMarker prefixes every subject the spike writes; such text is ours
	// and kept so the evidence stays readable.
	spikeMarker = "moose spike"
)

var (
	emailRe = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9\-]+(?:\.[A-Za-z0-9\-]+)*\.[A-Za-z]{2,}`)
	msgIDRe = regexp.MustCompile(`<[^<>\s]+>`)
)

// secretKeys are dropped wherever they appear.
var secretKeys = map[string]bool{
	"access_token": true, "refresh_token": true, "id_token": true, "device_code": true,
	"authorization": true, "client_secret": true, "assertion": true,
}

// freeTextKeys hold user-authored text: replaced unless the spike wrote it.
var freeTextKeys = map[string]bool{"subject": true, "bodyPreview": true, "content": true, "location": true, "locations": true, "comment": true}

var msgIDHeaders = map[string]bool{"message-id": true, "in-reply-to": true, "references": true}

// redactor rewrites evidence before it touches disk: addresses become
// example.com addresses, display names and user text are replaced, message ids
// get stable placeholders (so equality across exchanges stays visible) and
// token fields are dropped.
type redactor struct {
	user     map[string]bool
	attendee string
	names    []string
	msgIDs   map[string]string
}

func newRedactor() *redactor {
	return &redactor{user: map[string]bool{}, msgIDs: map[string]string{}}
}

func (r *redactor) addUser(addr string) {
	if addr = strings.ToLower(strings.TrimSpace(addr)); addr != "" {
		r.user[addr] = true
	}
}

func (r *redactor) setAttendee(addr string) { r.attendee = strings.ToLower(strings.TrimSpace(addr)) }

func (r *redactor) addName(n string) {
	if n = strings.TrimSpace(n); len(n) >= 2 && n != redactedName {
		r.names = append(r.names, n)
	}
}

func (r *redactor) address(a string) string {
	l := strings.ToLower(a)
	switch {
	case r.attendee != "" && l == r.attendee:
		return attendeeExample
	case r.user[l]:
		return userExample
	case strings.HasSuffix(l, "@example.com") || strings.HasSuffix(l, ".invalid"):
		return a
	default:
		return otherExample
	}
}

func (r *redactor) msgID(v string) string {
	return msgIDRe.ReplaceAllStringFunc(v, func(id string) string {
		if p, ok := r.msgIDs[id]; ok {
			return p
		}
		p := fmt.Sprintf("<msgid-%d@example.invalid>", len(r.msgIDs)+1)
		r.msgIDs[id] = p
		return p
	})
}

// Text redacts a free string: MIME header lines carrying message ids, then
// email addresses, then known display names.
func (r *redactor) Text(s string) string {
	if strings.Contains(s, "\n") {
		lines := strings.Split(s, "\n")
		for i, ln := range lines {
			lines[i] = r.line(ln)
		}
		s = strings.Join(lines, "\n")
	} else {
		s = r.line(s)
	}
	for _, n := range r.names {
		s = replaceFold(s, n, redactedName)
	}
	return s
}

func (r *redactor) line(ln string) string {
	if k, _, ok := strings.Cut(ln, ":"); ok && msgIDHeaders[strings.ToLower(strings.TrimSpace(k))] {
		return r.msgID(ln)
	}
	if msgIDRe.MatchString(ln) && strings.HasPrefix(strings.TrimSpace(ln), "<") && !strings.ContainsAny(strings.TrimSpace(ln), " \t") {
		// continuation line of a References header
		return r.msgID(ln)
	}
	return emailRe.ReplaceAllStringFunc(ln, r.address)
}

func replaceFold(s, old, repl string) string {
	lo, lold := strings.ToLower(s), strings.ToLower(old)
	var b strings.Builder
	for {
		i := strings.Index(lo, lold)
		if i < 0 {
			b.WriteString(s)
			return b.String()
		}
		b.WriteString(s[:i])
		b.WriteString(repl)
		s, lo = s[i+len(old):], lo[i+len(old):]
	}
}

func isSpikeText(v any) bool {
	s, ok := v.(string)
	return ok && strings.HasPrefix(strings.ToLower(strings.TrimSpace(s)), spikeMarker)
}

// Value redacts a decoded JSON value and returns a copy.
func (r *redactor) Value(v any) any { return r.value("", v, nil) }

func (r *redactor) value(key string, v any, parent map[string]any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		// A header object {name, value}: value redaction depends on name.
		hname, isHeader := t["name"].(string)
		_, hasValue := t["value"]
		isHeader = isHeader && hasValue && len(t) <= 3
		for k, cv := range t {
			lk := strings.ToLower(k)
			switch {
			case secretKeys[lk]:
				continue
			case isHeader && k == "name":
				out[k] = cv
			case isHeader && k == "value":
				s, _ := cv.(string)
				if msgIDHeaders[strings.ToLower(hname)] {
					out[k] = r.msgID(s)
				} else {
					out[k] = r.Text(s)
				}
			case key == "emailAddress" && k == "name":
				out[k] = redactedName
			case k == "address":
				s, _ := cv.(string)
				out[k] = r.address(s)
			case k == "internetMessageId":
				s, _ := cv.(string)
				out[k] = r.msgID(s)
			case k == "displayName" || k == "givenName" || k == "surname" || k == "name":
				if _, ok := cv.(string); ok && !isSpikeText(cv) {
					out[k] = redactedName
				} else {
					out[k] = r.value(k, cv, t)
				}
			case freeTextKeys[k] && !isSpikeText(cv) && !isSpikeText(t["subject"]) && !isSpikeText(parentSubject(parent)):
				if cv != nil {
					out[k] = redactedText
				}
			default:
				out[k] = r.value(k, cv, t)
			}
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, e := range t {
			out[i] = r.value(key, e, parent)
		}
		return out
	case string:
		return r.Text(t)
	default:
		return v
	}
}

func parentSubject(p map[string]any) any {
	if p == nil {
		return nil
	}
	return p["subject"]
}
