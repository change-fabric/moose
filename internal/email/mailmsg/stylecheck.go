package mailmsg

import (
	"regexp"
	"strconv"
	"strings"
)

// maxStyle is the longest inline style attribute CheckHTML reads.
const maxStyle = 4 << 10

// A style attribute is an allow-list of properties and values, never a filter
// for bad ones. A declaration passes only when its property is listed and its
// whole value is made of keywords, numbers with units, hex colours and the
// rgb/rgba/hsl/hsla functions. There are no quotes, escapes, comments, url(),
// attr(), counter(), var() or other functions, no !important, no custom
// properties and no at-rules, so a style cannot load anything or add text.
var stylePlainProps = map[string]bool{
	"color": true, "background-color": true,
	"font-family": true, "font-size": true, "font-weight": true, "font-style": true,
	"text-align": true, "text-decoration": true, "line-height": true,
	"width": true, "height": true, "max-width": true, "vertical-align": true,
	"border-collapse": true,
}

var styleBoxProp = regexp.MustCompile(`^(margin|padding|border)(-(top|right|bottom|left))?(-(color|style|width))?$`)

// styleKeywordProps limit a property to a small set of keywords.
var styleKeywordProps = map[string]map[string]bool{
	"display":         {"block": true, "inline": true, "inline-block": true, "none": true, "table": true, "table-cell": true, "table-row": true},
	"list-style-type": {"disc": true, "circle": true, "square": true, "decimal": true, "none": true},
}

const styleToken = `(?:[a-z][a-z0-9-]*|-?(?:[0-9]+\.?[0-9]*|\.[0-9]+)(?:%|[a-z]{1,4})?|#[0-9a-f]{3,8}|(?:rgb|rgba|hsl|hsla)\([0-9a-z.%\s,/-]*\))`

var styleValue = regexp.MustCompile(`^` + styleToken + `(?:[\s,]+` + styleToken + `)*$`)

// styleOffence returns why a style attribute is refused, or "".
func styleOffence(css string) string {
	if len(css) > maxStyle {
		return "a style is longer than " + strconv.Itoa(maxStyle) + " bytes"
	}
	for _, decl := range strings.Split(css, ";") {
		if strings.TrimSpace(decl) == "" {
			continue
		}
		prop, val, ok := strings.Cut(decl, ":")
		prop = strings.ToLower(strings.TrimSpace(prop))
		val = strings.ToLower(strings.TrimSpace(val))
		if !ok || prop == "" {
			return "a style has a declaration that is not property:value"
		}
		if kw, listed := styleKeywordProps[prop]; listed {
			if !kw[val] {
				return "a style value " + strconv.Quote(clipv(val)) + " is not allowed for " + prop
			}
			continue
		}
		if !stylePlainProps[prop] && !styleBoxProp.MatchString(prop) {
			return "a style property " + strconv.Quote(clipv(prop)) + " is not allowed"
		}
		if !styleValue.MatchString(val) {
			return "a style value " + strconv.Quote(clipv(val)) + " is not allowed for " + prop
		}
	}
	return ""
}
