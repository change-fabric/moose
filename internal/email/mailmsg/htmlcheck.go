package mailmsg

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/net/html"

	"github.com/change-fabric/moose/internal/htmltext"
)

// HTML limits. They are well under MaxRaw so the quoted-printable encoding of
// the body and the text alternative still fit in one message.
const (
	MaxHTML      = 96 << 10
	MaxHTMLDepth = 32
	// MaxExtracted is the most extracted text an approval shows. HTML that reads
	// as more is refused, so no part of a message is beyond the approver.
	MaxExtracted = 16 << 10
	maxHTMLTags  = 4000
	maxStyle     = 4 << 10
	maxOffences  = 12
)

// allowedTags is the whole HTML vocabulary moose sends. Anything else refuses
// the draft and is never rewritten or dropped.
var allowedTags = map[string]bool{
	"html": true, "head": true, "body": true, "style": true,
	"p": true, "div": true, "span": true, "br": true, "hr": true,
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true,
	"b": true, "strong": true, "i": true, "em": true, "u": true, "s": true, "strike": true,
	"sub": true, "sup": true, "small": true, "blockquote": true, "pre": true, "code": true,
	"ul": true, "ol": true, "li": true, "dl": true, "dt": true, "dd": true,
	"table": true, "thead": true, "tbody": true, "tfoot": true, "tr": true, "td": true, "th": true,
	"caption": true, "colgroup": true, "col": true,
	"a": true, "img": true,
}

var voidTags = map[string]bool{"br": true, "hr": true, "col": true, "img": true}

var globalAttrs = map[string]bool{"style": true, "class": true, "title": true, "lang": true, "dir": true}

var tagAttrs = map[string]map[string]bool{
	"a":     {"href": true},
	"img":   {"src": true, "alt": true, "width": true, "height": true},
	"td":    {"colspan": true, "rowspan": true, "align": true, "valign": true, "width": true, "height": true},
	"th":    {"colspan": true, "rowspan": true, "align": true, "valign": true, "width": true, "height": true},
	"table": {"width": true, "border": true, "cellpadding": true, "cellspacing": true, "align": true},
	"col":   {"span": true, "width": true}, "colgroup": {"span": true},
	"ol": {"start": true, "type": true}, "li": {"value": true},
	"p": {"align": true}, "div": {"align": true},
}

// allowedAttr reports whether tag may carry attr.
func allowedAttr(tag, attr string) bool { return globalAttrs[attr] || tagAttrs[tag][attr] }

var cssEscape = regexp.MustCompile(`\\([0-9a-fA-F]{1,6}[ \t\r\n\f]?|[^\n])`)
var styleContent = regexp.MustCompile(`(^|[;{}])content:`)
// styleMarkerString is a list marker given as a string (list-style-type:"x"),
// which shows text the preview does not.
var styleMarkerString = regexp.MustCompile(`list-style[a-z-]*:[^;}]*["']`)
var cssComment = regexp.MustCompile(`(?s)/\*.*?(\*/|$)`)

// styleBanned are the CSS substrings that load something or run code. They are
// matched after CSS escapes are decoded, comments and whitespace are removed
// and case is folded.
var styleBanned = []string{"url(", "expression", "@import", "behavior", "-moz-binding", "image-set(", "src(", "javascript:", "</", "@counter-style"}

func styleOffence(css string) string {
	if len(css) > maxStyle {
		return "a style is longer than " + strconv.Itoa(maxStyle) + " bytes"
	}
	// A comment delimiter inside a CSS string is not a comment, so the check
	// runs both with comments removed and with them left in; either refuses.
	if o := styleOffenceMode(css, true); o != "" {
		return o
	}
	return styleOffenceMode(css, false)
}

func styleOffenceMode(css string, stripComments bool) string {
	prev := ""
	for css != prev { // decode until stable so a doubled escape cannot hide a word
		prev = css
		css = cssEscape.ReplaceAllStringFunc(css, func(m string) string {
			h := strings.TrimSpace(m[1:])
			if n, err := strconv.ParseUint(h, 16, 32); err == nil && isHex(h) {
				if n == 0 || n > unicode.MaxRune {
					return "�"
				}
				return string(rune(n))
			}
			return m[1:]
		})
		if stripComments {
			css = cssComment.ReplaceAllString(css, "")
		}
	}
	var b strings.Builder
	for _, r := range strings.ToLower(css) {
		if unicode.IsSpace(r) || r == 0 || unicode.IsControl(r) {
			continue
		}
		b.WriteRune(r)
	}
	flat := b.String()
	for _, w := range styleBanned {
		if strings.Contains(flat, w) {
			return "a style uses " + strconv.Quote(w)
		}
	}
	// Generated content (p::after{content:"..."}) adds text no preview can show.
	if styleContent.MatchString(flat) {
		return `a style uses "content:"`
	}
	if styleMarkerString.MatchString(flat) {
		return `a style uses a string as a list marker`
	}
	return ""
}

func isHex(s string) bool {
	for _, r := range s {
		if !strings.ContainsRune("0123456789abcdefABCDEF", r) {
			return false
		}
	}
	return s != ""
}

// CheckHTML is the allow-list gate for an HTML body. cids is the set of
// Content-IDs of parts in the message; an image may only point at one of them
// with cid:. It returns a *Problem naming every offence found (up to a dozen),
// or nil. It never changes the HTML.
func CheckHTML(s string, cids map[string]bool) error {
	if len(s) > MaxHTML {
		return problemf("the HTML body is %d bytes; the limit is %d KB", len(s), MaxHTML>>10)
	}
	seen := map[string]bool{}
	var offences []string
	add := func(format string, a ...any) {
		msg := fmt.Sprintf(format, a...)
		if !seen[msg] && len(offences) < maxOffences {
			seen[msg] = true
			offences = append(offences, msg)
		}
	}
	z := html.NewTokenizer(strings.NewReader(s))
	z.SetMaxBuf(MaxHTML + 1024)
	var open []string // open non-void tags, as the tree builder would hold them
	tags, inStyle := 0, false
	var styleText strings.Builder
loop:
	for {
		switch z.Next() {
		case html.ErrorToken:
			if err := z.Err(); err != nil && !errors.Is(err, io.EOF) {
				add("the HTML could not be read (%v)", err)
			}
			break loop
		case html.CommentToken:
			add("%s", "comments are not allowed (including conditional comments)")
		case html.DoctypeToken:
		case html.TextToken:
			if inStyle {
				styleText.Write(z.Text())
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			name, hasAttr := z.TagName()
			tag := string(name)
			tags++
			if tags > maxHTMLTags {
				add("the HTML has more than %d tags", maxHTMLTags)
				break loop
			}
			if !allowedTags[tag] {
				add("tag <%s> is not allowed", tag)
			}
			for hasAttr {
				var k, v []byte
				k, v, hasAttr = z.TagAttr()
				attrOffence(tag, string(k), string(v), cids, add)
			}
			if !voidTags[tag] {
				open = append(open, tag)
				if len(open) > MaxHTMLDepth {
					add("the HTML nests deeper than %d levels", MaxHTMLDepth)
					break loop
				}
				if tag == "style" {
					inStyle = true
				}
			}
		case html.EndTagToken:
			name, _ := z.TagName()
			tag := string(name)
			if !allowedTags[tag] {
				add("tag </%s> is not allowed", tag)
			}
			// The tokenizer drops end-tag attributes, so read them from the raw tag.
			raw := strings.TrimSuffix(strings.TrimPrefix(string(z.Raw()), "</"), ">")
			if len(raw) >= len(tag) && strings.Trim(raw[len(tag):], " \t\r\n\f/") != "" {
				// HTML tree building turns </br ...> into a start tag and keeps
				// its attributes, so an end tag may carry none.
				add("end tag </%s> has attributes, which are not allowed", tag)
			}
			// An end tag closes up to its matching open tag. One with no open
			// match (including </br>, which the tree builder reads as <br>)
			// closes nothing, so it cannot lower the depth.
			for i := len(open) - 1; i >= 0; i-- {
				if open[i] == tag {
					open = open[:i]
					break
				}
			}
			if tag == "style" && inStyle {
				inStyle = false
				if o := styleOffence(styleText.String()); o != "" {
					add("a <style> block is refused: %s", strings.TrimPrefix(o, "a style "))
				}
				styleText.Reset()
			}
		}
	}
	if inStyle {
		if o := styleOffence(styleText.String()); o != "" {
			add("a <style> block is refused: %s", strings.TrimPrefix(o, "a style "))
		}
	}
	if len(offences) == 0 {
		if _, err := html.Parse(strings.NewReader(s)); err != nil {
			add("the HTML cannot be parsed into a document (%v)", err)
		}
	}
	if len(offences) == 0 && len(htmltext.ConvertShowingHidden(s)) > MaxExtracted {
		add("the HTML reads as more than %d KB of text, more than an approval can show in full", MaxExtracted>>10)
	}
	if len(offences) == 0 {
		return nil
	}
	sort.Strings(offences)
	return problemf("the HTML body is refused and was not changed: %s. moose sends only text, table and inline formatting tags, https and mailto links, and cid: images that name a part of the message", strings.Join(offences, "; "))
}

func attrOffence(tag, k, v string, cids map[string]bool, add func(string, ...any)) {
	switch {
	case strings.HasPrefix(k, "on"):
		add("event handler attribute %q is not allowed", k)
	case !allowedAttr(tag, k):
		add("attribute %q is not allowed on <%s>", k, tag)
	case k == "style":
		if o := styleOffence(v); o != "" {
			add("%s", "an inline "+strings.TrimPrefix(o, "a "))
		}
	case k == "href":
		if !hrefOK(v) {
			add("link target %q is not allowed; use https: or mailto:", clipv(v))
		}
	case k == "src":
		id, ok := strings.CutPrefix(strings.TrimSpace(v), "cid:")
		if !ok || id == "" || !cids[strings.Trim(id, "<>")] {
			add("image source %q is not allowed; use cid: naming a part of this message", clipv(v))
		}
	}
}

func clipv(s string) string {
	if len(s) > 60 {
		return strings.ToValidUTF8(s[:60], "") + "..."
	}
	return s
}

func hrefOK(v string) bool {
	for _, r := range v {
		if r <= 0x20 || r == 0x7f || unicode.IsControl(r) {
			return false
		}
	}
	l := strings.ToLower(v)
	return strings.HasPrefix(l, "https://") && len(l) > len("https://") || strings.HasPrefix(l, "mailto:") && len(l) > len("mailto:")
}

// LinkWarnings lists links whose visible text names a different site than the
// link goes to ("paypal.com" that opens evil.example). It reads HTML that
// CheckHTML accepted. The warnings quote hosts only.
func LinkWarnings(h string) []string {
	doc, err := html.Parse(strings.NewReader(h))
	if err != nil {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "a" {
			href := ""
			for _, a := range n.Attr {
				if a.Key == "href" {
					href = a.Val
				}
			}
			if to := hostOf(href); to != "" {
				if shown := shownHost(nodeText(n)); shown != "" && shown != to {
					w := "link text shows " + shown + " but the link goes to " + to
					if !seen[w] {
						seen[w] = true
						out = append(out, w)
					}
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return out
}

func nodeText(n *html.Node) string {
	var b strings.Builder
	var f func(*html.Node)
	f = func(n *html.Node) {
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			f(c)
		}
	}
	f(n)
	return strings.TrimSpace(b.String())
}

func hostOf(href string) string {
	u, err := url.Parse(strings.TrimSpace(href))
	if err != nil || !strings.EqualFold(u.Scheme, "https") {
		return ""
	}
	return normHost(u.Hostname())
}

func normHost(h string) string { return strings.TrimPrefix(strings.ToLower(h), "www.") }

var bareDomain = regexp.MustCompile(`^(?i:[a-z0-9-]+(\.[a-z0-9-]+)*\.[a-z]{2,})(:\d+)?(/\S*)?$`)

// shownHost is the host a link's visible text claims, or "" when the text is
// not a URL or a bare domain.
func shownHost(t string) string {
	t = strings.TrimSpace(t)
	if strings.ContainsAny(t, " \t\r\n") {
		return ""
	}
	if strings.Contains(t, "://") {
		if u, err := url.Parse(t); err == nil && u.Hostname() != "" {
			return normHost(u.Hostname())
		}
		return ""
	}
	if bareDomain.MatchString(t) {
		if u, err := url.Parse("https://" + t); err == nil {
			return normHost(u.Hostname())
		}
	}
	return ""
}

var urlRun = regexp.MustCompile(`(?i)(https?://|mailto:)\S+`)

// ExtractedText is the plain text a reader of the HTML would see, capped for
// the approval page.
func ExtractedText(h string) string {
	t := htmltext.ConvertShowingHidden(h)
	if len(t) > MaxExtracted {
		t = strings.ToValidUTF8(t[:MaxExtracted], "") + "\n[cut]"
	}
	return t
}

// TextMismatch reports whether the plain-text alternative and the HTML say
// materially different things: more than a quarter of the words of either are
// missing from the other. Link targets are ignored.
func TextMismatch(text, h string) bool {
	a, b := wordSet(text), wordSet(htmltext.ConvertShowingHidden(h))
	return missing(a, b) > 0.25 || missing(b, a) > 0.25
}

func wordSet(s string) map[string]bool {
	s = urlRun.ReplaceAllString(strings.ToLower(s), " ")
	out := map[string]bool{}
	for _, w := range strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		out[w] = true
	}
	return out
}

// missing is the share of words in a that are not in b.
func missing(a, b map[string]bool) float64 {
	if len(a) == 0 {
		return 0
	}
	n := 0
	for w := range a {
		if !b[w] {
			n++
		}
	}
	return float64(n) / float64(len(a))
}
