//go:build spike

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const graphBase = "https://graph.microsoft.com/v1.0"

type gresp struct {
	Status int
	Header http.Header
	Body   []byte
	JSON   map[string]any
	Err    string
}

func (g gresp) ok() bool { return g.Status >= 200 && g.Status < 300 }

// code is the Graph error code, or the transport error, or "".
func (g gresp) code() string {
	if g.Err != "" {
		return "transport: " + g.Err
	}
	return gs(g.JSON, "error", "code")
}

func (g gresp) summary() string {
	if g.ok() {
		return strconv.Itoa(g.Status)
	}
	return fmt.Sprintf("%d %s", g.Status, g.code())
}

type ropts struct {
	noImmutable bool
	prefer      []string
	headers     map[string]string
	token       string
}

type opt func(*ropts)

func withoutImmutable() opt  { return func(o *ropts) { o.noImmutable = true } }
func prefer(v string) opt    { return func(o *ropts) { o.prefer = append(o.prefer, v) } }
func tz(zone string) opt     { return prefer(fmt.Sprintf("outlook.timezone=%q", zone)) }
func withToken(t string) opt { return func(o *ropts) { o.token = t } }
func header(k, v string) opt {
	return func(o *ropts) {
		if o.headers == nil {
			o.headers = map[string]string{}
		}
		o.headers[k] = v
	}
}

// exchange is one recorded request/answer, redacted at write time.
type exchange struct {
	Method   string            `json:"method"`
	Path     string            `json:"path"`
	Prefer   []string          `json:"prefer,omitempty"`
	ReqHdrs  map[string]string `json:"request_headers,omitempty"`
	ReqBody  any               `json:"request_body,omitempty"`
	Status   int               `json:"status"`
	RespHdrs map[string]string `json:"response_headers,omitempty"`
	RespBody any               `json:"response_body,omitempty"`
	Err      string            `json:"error,omitempty"`
}

var keptRespHeaders = []string{"Content-Type", "ETag", "Retry-After", "Location", "Preference-Applied", "request-id", "Content-Length"}

// q builds a Graph path with OData query options. Keys keep their literal $;
// values are percent-encoded with %20 for spaces.
func q(path string, kv ...string) string {
	var b strings.Builder
	b.WriteString(path)
	for i := 0; i+1 < len(kv); i += 2 {
		if i == 0 {
			b.WriteByte('?')
		} else {
			b.WriteByte('&')
		}
		b.WriteString(kv[i])
		b.WriteByte('=')
		b.WriteString(strings.ReplaceAll(url.QueryEscape(kv[i+1]), "+", "%20"))
	}
	return b.String()
}

// call sends one Graph request with the account token. Every request carries
// Prefer: IdType="ImmutableId" unless withoutImmutable is given.
func (s *spike) call(method, path string, body any, opts ...opt) gresp {
	var o ropts
	for _, f := range opts {
		f(&o)
	}
	full := path
	if !strings.HasPrefix(path, "https://") {
		full = graphBase + path
	} else if !strings.HasPrefix(path, graphBase+"/") {
		return gresp{Err: "refusing non-Graph URL"}
	}
	var payload []byte
	if body != nil {
		payload, _ = json.Marshal(body)
	}
	prefs := o.prefer
	if !o.noImmutable {
		prefs = append([]string{`IdType="ImmutableId"`}, prefs...)
	}
	tok := o.token
	if tok == "" {
		tok = s.tok.access
	}

	var g gresp
	for attempt := 0; attempt < 4; attempt++ {
		g = s.send(method, full, payload, prefs, o.headers, tok)
		if g.Status != 429 && g.Status != 503 && g.Status != 504 {
			break
		}
		wait := 5
		if ra, err := strconv.Atoi(g.Header.Get("Retry-After")); err == nil {
			wait = min(max(ra, 1), 30)
		}
		time.Sleep(time.Duration(wait) * time.Second)
	}

	ex := exchange{Method: method, Path: strings.TrimPrefix(full, graphBase), Prefer: prefs, ReqHdrs: o.headers, Status: g.Status, Err: g.Err}
	if payload != nil {
		var rb any
		_ = json.Unmarshal(payload, &rb)
		ex.ReqBody = rb
	}
	if g.Header != nil {
		ex.RespHdrs = map[string]string{}
		for _, h := range keptRespHeaders {
			if v := g.Header.Get(h); v != "" {
				ex.RespHdrs[h] = v
			}
		}
	}
	if g.JSON != nil {
		ex.RespBody = g.JSON
	} else if len(g.Body) > 0 {
		ex.RespBody = fmt.Sprintf("<%d bytes %s>", len(g.Body), g.Header.Get("Content-Type"))
	}
	s.rec = append(s.rec, ex)
	return g
}

func (s *spike) send(method, full string, payload []byte, prefs []string, hdrs map[string]string, tok string) gresp {
	var rd io.Reader
	if payload != nil {
		rd = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(s.ctx, method, full, rd)
	if err != nil {
		return gresp{Err: err.Error()}
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, p := range prefs {
		req.Header.Add("Prefer", p)
	}
	for k, v := range hdrs {
		req.Header.Set(k, v)
	}
	resp, err := s.hc.Do(req)
	if err != nil {
		return gresp{Err: err.Error()}
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	g := gresp{Status: resp.StatusCode, Header: resp.Header, Body: b}
	if strings.Contains(resp.Header.Get("Content-Type"), "json") && len(b) > 0 {
		var m map[string]any
		if json.Unmarshal(b, &m) == nil {
			g.JSON = m
		}
	}
	return g
}

// JSON navigation helpers.

func get(v any, path ...string) any {
	for _, p := range path {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[p]
	}
	return v
}

func gs(v any, path ...string) string {
	switch t := get(v, path...).(type) {
	case nil:
		return ""
	case string:
		return t
	default:
		return fmt.Sprint(t)
	}
}

func arr(v any, path ...string) []any {
	a, _ := get(v, path...).([]any)
	return a
}

func recipients(addrs ...string) []map[string]any {
	out := make([]map[string]any, 0, len(addrs))
	for _, a := range addrs {
		out = append(out, map[string]any{"emailAddress": map[string]any{"address": a}})
	}
	return out
}

// mimeHeaders returns the header block of a raw MIME message, unfolded.
func mimeHeaders(raw []byte) (names []string, values map[string][]string) {
	values = map[string][]string{}
	head := string(raw)
	if i := strings.Index(head, "\r\n\r\n"); i >= 0 {
		head = head[:i]
	} else if i := strings.Index(head, "\n\n"); i >= 0 {
		head = head[:i]
	}
	var cur string
	for _, ln := range strings.Split(strings.ReplaceAll(head, "\r\n", "\n"), "\n") {
		if ln == "" {
			continue
		}
		if (ln[0] == ' ' || ln[0] == '\t') && cur != "" {
			vs := values[cur]
			vs[len(vs)-1] += " " + strings.TrimSpace(ln)
			continue
		}
		k, v, ok := strings.Cut(ln, ":")
		if !ok {
			continue
		}
		cur = k
		if _, seen := values[k]; !seen {
			names = append(names, k)
		}
		values[k] = append(values[k], strings.TrimSpace(v))
	}
	return names, values
}

// nextLinkParams lists the query parameter names of an @odata.nextLink.
func nextLinkParams(link string) []string {
	u, err := url.Parse(link)
	if err != nil {
		return nil
	}
	var keys []string
	for k := range u.Query() {
		keys = append(keys, k)
	}
	return sortStrings(keys)
}
