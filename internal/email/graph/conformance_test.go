package graph_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/email/graph"
	"github.com/change-fabric/moose/internal/email/provider"
	"github.com/change-fabric/moose/internal/email/provider/providertest"
	"github.com/change-fabric/moose/internal/graphapi"
)

// stub is a small in-memory Graph REST server: enough of mailFolders, messages,
// attachments and $value for RunRead. It speaks Graph's JSON and error shapes
// (the error bodies and the folder list are the synthetic fixtures), and it
// enforces the request rules the client must follow: the ImmutableId Prefer
// header, and Exchange's InefficientFilter restriction on $orderby. Like the
// live $search answer seen in issue #141, a $search page carries REST ids
// despite the header, and POST translateExchangeIds maps them back.
type stub struct {
	mu   sync.Mutex
	msgs []*stubMsg
	seq  int
	fail providertest.Failure
	base string // server URL plus /v1.0, for nextLink
	// requests records "METHOD path?query" for assertions.
	requests []string
	// prefers records the Prefer header of each request, in step with requests.
	prefers []string
	// delivered is what the recipient side holds for each accepted send.
	delivered [][]byte
	// sendAccepts counts POST .../send calls the stub accepted.
	sendAccepts int
	// mutateSent, when set, rewrites a message as it is delivered, so a test can
	// make the Sent copy differ from what was approved.
	mutateSent func(*stubMsg)
	// failPatch makes every PATCH of a message answer 500.
	failPatch bool
	// ignoreBodyPref serves an HTML body as HTML even when text is preferred.
	ignoreBodyPref bool
	// replyIn is the message parameter of the last createReply call.
	replyIn *inMessage
}

type stubMsg struct {
	id, conv, folder, subject, body string
	from                            provider.Address
	to                              []provider.Address
	date                            time.Time
	unread                          bool
	att                             *providertest.SeedAttachment
	attID                           string
	// Draft and send state (draftstub_test.go).
	cc, bcc  []provider.Address
	isDraft  bool
	modified time.Time
	sent     time.Time
	msgID    string
	// inReplyTo is set by createReply only, as Exchange does; it is served as an
	// extended property when a GET expands it.
	inReplyTo string
	hasAtt    bool
	htmlBody  bool
}

// folderIDs are the ids in testdata/synthetic/mailfolders.json.
var folderIDs = map[string]string{
	provider.MailboxInbox: "AAFolderInbox=", provider.MailboxSent: "AAFolderSent=", provider.MailboxDraft: "AAFolderDrafts=",
	provider.MailboxTrash: "AAFolderDeleted=", provider.MailboxSpam: "AAFolderJunk=",
}

var aliases = map[string]string{
	"inbox": provider.MailboxInbox, "sentitems": provider.MailboxSent, "drafts": provider.MailboxDraft,
	"deleteditems": provider.MailboxTrash, "junkemail": provider.MailboxSpam,
}

// fixture reads a synthetic fixture. A missing one panics, which fails the
// test loudly whether it is read from a test or from the stub's handler.
func fixture(name string) []byte {
	b, err := os.ReadFile(filepath.Join("testdata", "synthetic", name))
	if err != nil {
		panic(err)
	}
	return b
}

func (s *stub) SeedMessage(t *testing.T, m providertest.SeedMessage) providertest.Seeded {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	sm := &stubMsg{id: "AAMkMsg" + strconv.Itoa(s.seq) + "=", folder: folderIDs[m.Mailbox], subject: m.Subject, body: m.Body,
		from: m.From, to: m.To, date: m.Date, unread: m.Unread, att: m.Attachment}
	sm.conv = "AAQkConvSolo" + strconv.Itoa(s.seq) + "="
	if m.ThreadKey != "" {
		sm.conv = "AAQkConv-" + m.ThreadKey + "="
	}
	if m.Attachment != nil {
		sm.attID = "AAAtt" + strconv.Itoa(s.seq) + "="
	}
	s.msgs = append(s.msgs, sm)
	return providertest.Seeded{ID: sm.id, ThreadID: sm.conv, AttachmentID: sm.attID}
}

func (s *stub) Fail(t *testing.T, f providertest.Failure) {
	s.mu.Lock()
	s.fail = f
	s.mu.Unlock()
}

func (s *stub) Delivered(t *testing.T) [][]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([][]byte(nil), s.delivered...)
}

func (s *stub) Requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.requests...)
}

func gerr(w http.ResponseWriter, code int, fixtureName string, hdr map[string]string) {
	for k, v := range hdr {
		w.Header().Set(k, v)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write(fixture(fixtureName))
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (s *stub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, r.Method+" "+r.URL.RequestURI())
	s.prefers = append(s.prefers, r.Header.Get("Prefer"))
	if !strings.Contains(r.Header.Get("Prefer"), `IdType="ImmutableId"`) {
		http.Error(w, `{"error":{"code":"test","message":"missing Prefer IdType ImmutableId"}}`, http.StatusTeapot)
		return
	}
	switch s.fail {
	case providertest.FailAuth:
		gerr(w, http.StatusUnauthorized, "error_claims_challenge.json", map[string]string{
			"WWW-Authenticate": `Bearer realm="", authorization_uri="https://login.microsoftonline.com/common/oauth2/authorize", error="insufficient_claims", claims="eyJhY2Nlc3NfdG9rZW4iOnt9fQ=="`})
		return
	case providertest.FailRateLimit:
		gerr(w, http.StatusTooManyRequests, "error_throttled.json", map[string]string{"Retry-After": strconv.Itoa(int(providertest.RetryAfter / time.Second))})
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/v1.0/me/")
	segs := strings.Split(path, "/")
	if s.draftRoutes(w, r, path) {
		return
	}
	if r.Method == http.MethodPost && path == "translateExchangeIds" {
		s.translate(w, r)
		return
	}
	switch {
	case path == "mailFolders":
		_, _ = w.Write(fixture("mailfolders.json"))
	case len(segs) == 2 && segs[0] == "mailFolders" && aliases[segs[1]] != "":
		writeJSON(w, map[string]string{"id": folderIDs[aliases[segs[1]]]})
	case path == "messages":
		s.list(w, r, "")
	case len(segs) == 3 && segs[0] == "mailFolders" && segs[2] == "messages":
		folder := segs[1]
		if n, ok := aliases[folder]; ok {
			folder = folderIDs[n]
		}
		s.list(w, r, folder)
	case r.Method == http.MethodGet && len(segs) == 2 && segs[0] == "messages":
		if m := s.find(segs[1]); m != nil {
			v := s.render(m, true)
			// Extended properties come back only when the request expands them.
			if m.inReplyTo != "" && strings.Contains(r.URL.Query().Get("$expand"), "String 0x1042") {
				v["singleValueExtendedProperties"] = []map[string]string{{"id": "String 0x1042", "value": m.inReplyTo}, {"id": "String 0x1039", "value": "<root@example.com> " + m.inReplyTo}}
			}
			// Exchange converts an HTML body when the request prefers text.
			if b, ok := v["body"].(map[string]string); ok && !s.ignoreBodyPref && strings.Contains(r.Header.Get("Prefer"), `outlook.body-content-type="text"`) {
				b["contentType"] = "text"
			}
			writeJSON(w, v)
			return
		}
		gerr(w, http.StatusNotFound, "error_item_not_found.json", nil)
	case len(segs) >= 4 && segs[0] == "messages" && segs[2] == "attachments":
		m := s.find(segs[1])
		if m == nil || m.att == nil || m.attID != segs[3] {
			gerr(w, http.StatusNotFound, "error_item_not_found.json", nil)
			return
		}
		if len(segs) == 5 && segs[4] == "$value" {
			w.Header().Set("Content-Type", m.att.MIMEType)
			_, _ = w.Write(m.att.Data)
			return
		}
		writeJSON(w, s.renderAtt(m))
	default:
		gerr(w, http.StatusNotFound, "error_item_not_found.json", nil)
	}
}

// restPrefix marks the stub's REST (mutable) form of a message id.
const restPrefix = "REST-"

// translate answers POST /me/translateExchangeIds from restId to
// restImmutableEntryId. An id it cannot translate gets errorDetails and no
// targetId, as Graph's convertIdResult does.
func (s *stub) translate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		InputIDs     []string `json:"inputIds"`
		SourceIDType string   `json:"sourceIdType"`
		TargetIDType string   `json:"targetIdType"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.SourceIDType != "restId" || in.TargetIDType != "restImmutableEntryId" || len(in.InputIDs) > 1000 {
		gerr(w, http.StatusBadRequest, "error_inefficient_filter.json", nil)
		return
	}
	out := []map[string]any{}
	for _, id := range in.InputIDs {
		if m := s.find(strings.TrimPrefix(id, restPrefix)); m != nil && strings.HasPrefix(id, restPrefix) {
			out = append(out, map[string]any{"sourceId": id, "targetId": m.id})
			continue
		}
		out = append(out, map[string]any{"sourceId": id, "errorDetails": map[string]string{"code": "ErrorInvalidIdMalformed", "message": "Id is malformed."}})
	}
	writeJSON(w, map[string]any{"value": out})
}

func (s *stub) find(id string) *stubMsg {
	for _, m := range s.msgs {
		if m.id == id {
			return m
		}
	}
	return nil
}

func rcpts(l []provider.Address) []map[string]any {
	out := []map[string]any{}
	for _, a := range l {
		out = append(out, map[string]any{"emailAddress": map[string]string{"name": a.Name, "address": a.Email}})
	}
	return out
}

func (m *stubMsg) modifiedAt() time.Time {
	if m.modified.IsZero() {
		return m.date
	}
	return m.modified
}

func (s *stub) renderAtt(m *stubMsg) map[string]any {
	return map[string]any{"@odata.type": "#microsoft.graph.fileAttachment", "id": m.attID, "name": m.att.Filename,
		"contentType": m.att.MIMEType, "size": len(m.att.Data), "isInline": false}
}

func (s *stub) render(m *stubMsg, full bool) map[string]any {
	out := map[string]any{
		"id": m.id, "conversationId": m.conv, "parentFolderId": m.folder,
		"from":         map[string]any{"emailAddress": map[string]string{"name": m.from.Name, "address": m.from.Email}},
		"toRecipients": rcpts(m.to), "ccRecipients": []any{},
		"subject": m.subject, "receivedDateTime": m.date.UTC().Format(time.RFC3339), "sentDateTime": m.date.UTC().Format(time.RFC3339),
		"bodyPreview": m.body, "internetMessageId": "<" + m.id + "@example.com>", "isRead": !m.unread, "hasAttachments": m.att != nil || m.hasAtt,
		"isDraft": m.isDraft, "bccRecipients": rcpts(m.bcc), "lastModifiedDateTime": m.modifiedAt().UTC().Format(time.RFC3339),
	}
	if m.msgID != "" {
		out["internetMessageId"] = m.msgID
	}
	if !m.sent.IsZero() {
		out["sentDateTime"] = m.sent.UTC().Format(time.RFC3339)
	}
	if m.cc != nil {
		out["ccRecipients"] = rcpts(m.cc)
	}
	if full {
		ct := "text"
		if m.htmlBody {
			ct = "html"
		}
		out["body"] = map[string]string{"contentType": ct, "content": m.body}
		if m.att != nil {
			out["attachments"] = []any{s.renderAtt(m)}
		}
	}
	return out
}

// list answers a messages collection. It applies the filters CompileQuery and
// GetThread emit, rejects the filter and order combinations Exchange rejects,
// pages with $skip, and puts the whole original query in nextLink like Graph.
func (s *stub) list(w http.ResponseWriter, r *http.Request, folder string) {
	q := r.URL.Query()
	filter, search, orderby := q.Get("$filter"), q.Get("$search"), q.Get("$orderby")
	if search != "" && (filter != "" || orderby != "") {
		gerr(w, http.StatusBadRequest, "error_inefficient_filter.json", nil)
		return
	}
	if filter != "" && orderby != "" && !strings.HasPrefix(filter, "receivedDateTime") {
		gerr(w, http.StatusBadRequest, "error_inefficient_filter.json", nil)
		return
	}
	if strings.Contains(filter, "toRecipients/any(") {
		gerr(w, http.StatusBadRequest, "error_invalid_url_query_filter.json", nil)
		return
	}
	if strings.Contains(filter, "conversationId") && orderby != "" {
		gerr(w, http.StatusBadRequest, "error_inefficient_filter.json", nil)
		return
	}
	conv := ""
	if i := strings.Index(filter, "conversationId eq '"); i >= 0 {
		rest := filter[i+len("conversationId eq '"):]
		conv = rest[:strings.Index(rest, "'")]
	}
	imid := ""
	if i := strings.Index(filter, "internetMessageId eq '"); i >= 0 {
		rest := filter[i+len("internetMessageId eq '"):]
		imid = rest[:strings.Index(rest, "'")]
	}
	unread := strings.Contains(filter, "isRead eq false")
	sent := strings.Contains(filter, "isDraft eq false")
	var kql []kqlTerm
	if search != "" {
		kql = parseKQL(search)
	}
	var hits []*stubMsg
	for _, m := range s.msgs {
		switch {
		case folder != "" && m.folder != folder, conv != "" && m.conv != conv, unread && !m.unread,
			imid != "" && s.render(m, false)["internetMessageId"] != imid, sent && m.isDraft:
			continue
		case !matchKQL(m, kql):
			continue
		}
		hits = append(hits, m)
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].date.After(hits[j].date) })
	top, _ := strconv.Atoi(q.Get("$top"))
	if top <= 0 {
		top = 10
	}
	skip, _ := strconv.Atoi(q.Get("$skip"))
	if skip > len(hits) {
		skip = len(hits)
	}
	end := skip + top
	resp := map[string]any{}
	if end < len(hits) {
		next := url.Values{}
		for k, v := range q {
			next[k] = v
		}
		next.Set("$skip", strconv.Itoa(end))
		resp["@odata.nextLink"] = s.base + r.URL.Path[len("/v1.0"):] + "?" + next.Encode()
	} else {
		end = len(hits)
	}
	full := strings.Contains(q.Get("$select"), "body")
	out := []map[string]any{}
	for _, m := range hits[skip:end] {
		v := s.render(m, full)
		if search != "" {
			v["id"] = restPrefix + m.id
		}
		out = append(out, v)
	}
	resp["value"] = out
	writeJSON(w, resp)
}

// kqlTerm is one term of the KQL CompileQuery emits: op is "" for the bare
// phrase, else to, from, subject, hasattachment, received>= or received<.
type kqlTerm struct{ op, value string }

var kqlToken = regexp.MustCompile(`(\w+):"([^"]*)"|"([^"]*)"|(received(?:>=|<))(\S+)|(\w+):(\S+)`)

// parseKQL splits a $search value (outer quotes, inner quotes escaped) into terms.
func parseKQL(search string) []kqlTerm {
	inner := strings.ReplaceAll(strings.TrimSuffix(strings.TrimPrefix(search, `"`), `"`), `\"`, `"`)
	var out []kqlTerm
	for _, g := range kqlToken.FindAllStringSubmatch(inner, -1) {
		switch {
		case g[1] != "":
			out = append(out, kqlTerm{strings.ToLower(g[1]), strings.ToLower(g[2])})
		case g[3] != "":
			out = append(out, kqlTerm{"", strings.ToLower(g[3])})
		case g[4] != "":
			out = append(out, kqlTerm{g[4], g[5]})
		default:
			out = append(out, kqlTerm{strings.ToLower(g[6]), strings.ToLower(g[7])})
		}
	}
	return out
}

// matchKQL matches every term. Like Exchange may, it matches loosely: to and
// from are substrings (to of the name as well), and received bounds are whole
// UTC days, so tests see that Search makes times and ToExact exact itself.
func matchKQL(m *stubMsg, terms []kqlTerm) bool {
	day := m.date.UTC().Format("2006-01-02")
	for _, t := range terms {
		ok := true
		switch t.op {
		case "":
			ok = strings.Contains(strings.ToLower(m.subject+" "+m.body), t.value)
		case "to":
			ok = slices.ContainsFunc(m.to, func(a provider.Address) bool { return strings.Contains(strings.ToLower(a.Email+" "+a.Name), t.value) })
		case "from":
			ok = strings.Contains(strings.ToLower(m.from.Email), t.value)
		case "subject":
			ok = strings.Contains(strings.ToLower(m.subject), t.value)
		case "hasattachment":
			ok = (m.att != nil) == (t.value == "true")
		case "received>=":
			ok = day >= t.value
		case "received<":
			ok = day < t.value
		}
		if !ok {
			return false
		}
	}
	return true
}

func newGraph(t *testing.T) (*graph.Client, *stub) {
	t.Helper()
	s := &stub{}
	ts := httptest.NewServer(s)
	t.Cleanup(ts.Close)
	s.base = ts.URL + "/v1.0"
	g := graphapi.New(nil)
	g.BaseURL = s.base
	return graph.New(g), s
}

func graphFactory(t *testing.T) (provider.Provider, providertest.Seeder) {
	t.Helper()
	c, s := newGraph(t)
	return c, s
}

func TestConformanceAgainstAGraphStub(t *testing.T) {
	t.Run("Read", func(t *testing.T) { providertest.RunRead(t, graphFactory) })
	t.Run("Draft", func(t *testing.T) { providertest.RunDraft(t, graphFactory) })
	t.Run("Send", func(t *testing.T) {
		providertest.RunSend(t, func(t *testing.T) (provider.Provider, providertest.Seeder) {
			c, s := newGraph(t)
			c.PollInterval = time.Millisecond
			return c, s
		})
	})
}
