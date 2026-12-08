package agentinbox

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

// fakeDynamo keeps items per pk in insert order (sk order here), enough for
// PutItem (with attribute_not_exists), UpdateItem SET ttl, and Query.
type fakeDynamo struct {
	mu    sync.Mutex
	items map[string][]map[string]types.AttributeValue
}

func (f *fakeDynamo) PutItem(_ context.Context, in *dynamodb.PutItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	pk := str(in.Item, "pk")
	if aws.ToString(in.ConditionExpression) == "attribute_not_exists(pk)" && len(f.items[pk]) > 0 {
		return nil, &types.ConditionalCheckFailedException{}
	}
	f.items[pk] = append(f.items[pk], in.Item)
	return &dynamodb.PutItemOutput{}, nil
}

func (f *fakeDynamo) UpdateItem(_ context.Context, in *dynamodb.UpdateItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.UpdateItemOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, it := range f.items[str(in.Key, "pk")] {
		if str(it, "sk") == str(in.Key, "sk") {
			it["ttl"] = in.ExpressionAttributeValues[":t"]
		}
	}
	return &dynamodb.UpdateItemOutput{}, nil
}

func (f *fakeDynamo) Query(_ context.Context, in *dynamodb.QueryInput, _ ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	vals := in.ExpressionAttributeValues
	pk := vals[":pk"].(*types.AttributeValueMemberS).Value
	var out []map[string]types.AttributeValue
	for _, it := range f.items[pk] {
		sk := str(it, "sk")
		if v, ok := vals[":since"]; ok && sk <= v.(*types.AttributeValueMemberS).Value {
			continue
		}
		if v, ok := vals[":v"]; ok && !strings.HasPrefix(sk, v.(*types.AttributeValueMemberS).Value) {
			continue
		}
		out = append(out, it)
	}
	if in.ScanIndexForward != nil && !*in.ScanIndexForward {
		for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
			out[i], out[j] = out[j], out[i]
		}
	}
	if in.Limit != nil && int(*in.Limit) < len(out) {
		out = out[:*in.Limit]
	}
	return &dynamodb.QueryOutput{Items: out}, nil
}

const (
	patrickTok = "pppppppppppppppppppppppppppppppppppppppp"
	connerTok  = "cccccccccccccccccccccccccccccccccccccccc"
)

// restrictive is a configured allow-list, used only to prove lists deny.
var restrictive = Policy{
	Read:     map[string][]string{"patrick": {"*"}, "conner": {"CONNER", "SHARED"}},
	DocWrite: map[string][]string{"moose-qa-handoff": {"patrick"}, "cf-min-version": {"patrick"}, "*": {"patrick"}},
}

func newServer(t *testing.T) (*httptest.Server, *strings.Builder, *fakeDynamo) {
	t.Helper()
	return newServerWith(t, Policy{})
}

func newServerWith(t *testing.T, policy Policy) (*httptest.Server, *strings.Builder, *fakeDynamo) {
	t.Helper()
	var logs strings.Builder
	clock := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	db := &fakeDynamo{items: map[string][]map[string]types.AttributeValue{}}
	store := &Dynamo{Client: db, Table: "t",
		Now: func() time.Time { clock = clock.Add(time.Millisecond); return clock }}
	h := New(store, map[string]string{"patrick": patrickTok, "conner": connerTok, "short": "x"}, policy, slog.New(slog.NewJSONHandler(&logs, nil)))
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv, &logs, db
}

var seq int64

// signed builds a request signed as tok's party, with a unique timestamp so
// two identical calls are not replays of each other.
func signed(t *testing.T, method, target, tok, body string) *http.Request {
	t.Helper()
	req, _ := http.NewRequest(method, target, strings.NewReader(body))
	if tok != "" {
		party := map[string]string{patrickTok: "patrick", connerTok: "conner"}[tok]
		if party == "" {
			party = "patrick"
		}
		seq++
		ts := strconv.FormatInt(time.Now().Unix()-seq%200, 10)
		req.Header.Set("X-Inbox-Party", party)
		req.Header.Set("X-Inbox-Timestamp", ts)
		req.Header.Set("X-Inbox-Signature", Sign([]byte(tok), method, CanonicalTarget(req.URL), ts, []byte(body)))
	}
	return req
}

func send(t *testing.T, req *http.Request) (int, string, http.Header) {
	t.Helper()
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b), res.Header
}

func do(t *testing.T, method, target, tok, body string) (int, string, http.Header) {
	t.Helper()
	return send(t, signed(t, method, target, tok, body))
}

func TestRejectsMissingWrongAndShortTokens(t *testing.T) {
	srv, _, _ := newServer(t)
	for _, tok := range []string{"", "nope", "x"} {
		if code, _, _ := do(t, "GET", srv.URL+"/whoami", tok, ""); code != 401 {
			t.Errorf("token %q: got %d, want 401", tok, code)
		}
	}
	if code, body, _ := do(t, "GET", srv.URL+"/whoami", connerTok, ""); code != 200 || !strings.Contains(body, "conner") {
		t.Errorf("conner whoami: %d %s", code, body)
	}
}

func TestSendAndPollByCursor(t *testing.T) {
	srv, logs, _ := newServer(t)
	for _, subj := range []string{"one", "two", "three"} {
		if code, body, _ := do(t, "POST", srv.URL+"/messages/SHARED", patrickTok, `{"subject":"`+subj+`","body":"secret-body-`+subj+`"}`); code != 201 {
			t.Fatalf("send: %d %s", code, body)
		}
	}
	code, body, _ := do(t, "GET", srv.URL+"/messages/SHARED?limit=2", connerTok, "")
	if code != 200 || !strings.Contains(body, `"one"`) || strings.Contains(body, `"three"`) || !strings.Contains(body, `"from":"patrick"`) {
		t.Fatalf("first poll: %d %s", code, body)
	}
	cursor := body[strings.LastIndex(body, `"cursor":"`)+10:]
	cursor = cursor[:strings.Index(cursor, `"`)]
	_, body, _ = do(t, "GET", srv.URL+"/messages/SHARED?since="+url.QueryEscape(cursor), connerTok, "")
	if !strings.Contains(body, `"three"`) || strings.Contains(body, `"two"`) {
		t.Fatalf("second poll: %s", body)
	}
	if strings.Contains(logs.String(), "secret-body") || strings.Contains(logs.String(), patrickTok) {
		t.Fatal("logs carry message content or a token")
	}
}

func TestDocLatestVersionWinsAndOldVersionExpires(t *testing.T) {
	srv, _, db := newServer(t)
	if code, _, _ := do(t, "GET", srv.URL+"/docs/handoff", patrickTok, ""); code != 404 {
		t.Fatalf("missing doc: %d", code)
	}
	do(t, "PUT", srv.URL+"/docs/handoff", patrickTok, "v1 text")
	do(t, "PUT", srv.URL+"/docs/handoff", patrickTok, "v2 text")
	code, body, hdr := do(t, "GET", srv.URL+"/docs/handoff", connerTok, "")
	if code != 200 || body != "v2 text" || hdr.Get("X-Doc-Updated-By") != "patrick" || hdr.Get("X-Doc-Version") == "" {
		t.Fatalf("latest doc: %d %q %v", code, body, hdr)
	}
	versions := db.items["doc#handoff"]
	if _, ok := versions[0]["ttl"]; !ok {
		t.Error("replaced version has no TTL")
	}
	if _, ok := versions[1]["ttl"]; ok {
		t.Error("latest version has a TTL")
	}
}

func TestOpenByDefault(t *testing.T) {
	srv, _, _ := newServer(t)
	cases := []struct{ name, method, path, body string }{
		{"conner writes the handoff", "PUT", "/docs/moose-qa-handoff", "x"},
		{"conner writes cf-min-version", "PUT", "/docs/cf-min-version", "0.0.1"},
		{"conner polls patrick's role", "GET", "/messages/PATRICK", ""},
		{"conner sends to a dotted role", "POST", "/messages/moose.QA", `{"subject":"hi"}`},
		{"conner polls a dotted role", "GET", "/messages/moose.QA", ""},
	}
	for _, c := range cases {
		if code, body, _ := do(t, c.method, srv.URL+c.path, connerTok, c.body); code >= 300 {
			t.Errorf("%s: got %d %s", c.name, code, body)
		}
	}
	_, body, _ := do(t, "GET", srv.URL+"/messages/moose.QA", patrickTok, "")
	if !strings.Contains(body, `"role":"moose.QA"`) {
		t.Errorf("dotted role not kept as sent: %s", body)
	}
}

func TestConfiguredListDenies(t *testing.T) {
	srv, _, _ := newServerWith(t, restrictive)
	cases := []struct{ name, method, path, body string }{
		{"conner writes the handoff", "PUT", "/docs/moose-qa-handoff", "x"},
		{"conner writes cf-min-version", "PUT", "/docs/cf-min-version", "0.0.1"},
		{"conner writes an unlisted doc", "PUT", "/docs/other", "x"},
		{"conner polls patrick's role", "GET", "/messages/PATRICK", ""},
		{"conner polls another party's role", "GET", "/messages/DRYRUN", ""},
	}
	for _, c := range cases {
		if code, _, _ := do(t, c.method, srv.URL+c.path, connerTok, c.body); code != 403 {
			t.Errorf("%s: got %d, want 403", c.name, code)
		}
	}
	allowed := []struct{ name, method, path, tok, body string }{
		{"conner polls own role", "GET", "/messages/CONNER", connerTok, ""},
		{"conner sends to any role", "POST", "/messages/PATRICK", connerTok, `{"subject":"hi"}`},
		{"conner reads a doc", "GET", "/docs/none", connerTok, ""},
		{"patrick polls any role", "GET", "/messages/CONNER", patrickTok, ""},
		{"patrick writes the handoff", "PUT", "/docs/moose-qa-handoff", patrickTok, "x"},
	}
	for _, c := range allowed {
		if code, _, _ := do(t, c.method, srv.URL+c.path, c.tok, c.body); code == 403 || code == 401 {
			t.Errorf("%s: got %d", c.name, code)
		}
	}
}

func TestReplayIsRejected(t *testing.T) {
	srv, _, _ := newServer(t)
	req := signed(t, "POST", srv.URL+"/messages/SHARED", patrickTok, `{"subject":"once"}`)
	again := req.Clone(context.Background())
	again.Body = io.NopCloser(strings.NewReader(`{"subject":"once"}`))
	if code, _, _ := send(t, req); code != 201 {
		t.Fatalf("first: %d", code)
	}
	if code, _, _ := send(t, again); code != 409 {
		t.Fatalf("replay: got %d, want 409", code)
	}
}

func TestRejectsStaleTimestamp(t *testing.T) {
	srv, _, _ := newServer(t)
	req, _ := http.NewRequest("GET", srv.URL+"/whoami", nil)
	ts := strconv.FormatInt(time.Now().Add(-10*time.Minute).Unix(), 10)
	req.Header.Set("X-Inbox-Party", "patrick")
	req.Header.Set("X-Inbox-Timestamp", ts)
	req.Header.Set("X-Inbox-Signature", Sign([]byte(patrickTok), "GET", "/whoami", ts, nil))
	if code, _, _ := send(t, req); code != 401 {
		t.Fatalf("stale request: %d", code)
	}
}

func TestQueryIsSigned(t *testing.T) {
	srv, _, _ := newServer(t)
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	try := func(target, tsv string) int {
		req, _ := http.NewRequest("GET", srv.URL+target, nil)
		req.Header.Set("X-Inbox-Party", "patrick")
		req.Header.Set("X-Inbox-Timestamp", tsv)
		req.Header.Set("X-Inbox-Signature", Sign([]byte(patrickTok), "GET", "/messages/QA?limit=5", tsv, nil))
		code, _, _ := send(t, req)
		return code
	}
	if code := try("/messages/QA?limit=6", ts); code != 401 {
		t.Fatalf("tampered query: %d", code)
	}
	if code := try("/messages/QA", ts); code != 401 {
		t.Fatalf("dropped query: %d", code)
	}
	if code := try("/messages/QA?limit=5", ts); code != 200 {
		t.Fatalf("signed query: %d", code)
	}
}

func TestCanonicalTargetSortsKeys(t *testing.T) {
	u, _ := url.Parse("/messages/QA?since=a%23b&limit=5")
	if got := CanonicalTarget(u); got != "/messages/QA?limit=5&since=a%23b" {
		t.Fatalf("canonical: %q", got)
	}
}

func TestSizeLimits(t *testing.T) {
	srv, _, _ := newServer(t)
	big := strings.Repeat("a", MaxBodyBytes+1)
	if code, _, _ := do(t, "PUT", srv.URL+"/docs/big", patrickTok, big); code != 413 {
		t.Errorf("oversize doc: %d", code)
	}
	// A declared Content-Length over the cap is refused before any read or auth.
	req, _ := http.NewRequest("PUT", srv.URL+"/docs/big", strings.NewReader("small"))
	req.ContentLength = MaxBodyBytes + 1
	req.Body = io.NopCloser(io.MultiReader(strings.NewReader(big)))
	if code, _, _ := send(t, req); code != 413 {
		t.Errorf("oversize content-length: %d", code)
	}
	if code, _, _ := do(t, "GET", srv.URL+"/docs/..%2Fetc", patrickTok, ""); code == 200 {
		t.Errorf("bad name accepted")
	}
	if code, _, _ := do(t, "POST", srv.URL+"/messages/QA", patrickTok, `{"body":"no subject"}`); code != 400 {
		t.Errorf("subjectless message: %d", code)
	}
	if code, _, _ := do(t, "GET", srv.URL+"/messages/QA?limit=999", patrickTok, ""); code != 400 {
		t.Errorf("oversize limit: %d", code)
	}
}

// Signature test vectors, published in docs/agent-inbox.md.
func TestSignatureVectors(t *testing.T) {
	secret := []byte("test-secret-not-real-0123456789abcdef")
	vectors := []struct{ method, target, ts, body, want string }{
		{"GET", "/whoami", "1765200000", "", "d8352ad9eaf767fd2a900d657756e877b3b4281cc7822e731ac34caf17f655c2"},
		{"GET", "/messages/SHARED?limit=5&since=01765200000000000000%2300ff00ff", "1765200000", "", "05184032bd8bb02ea5fe4c13609136cee897b182f810e648c925e7cb1661e247"},
		{"POST", "/messages/PATRICK", "1765200123", `{"subject":"hello","body":"from dryrun"}`, "fb8a1294de07949a28ba6f3da034a7e6d744882415920ae1d955552ecb8c756a"},
	}
	for i, v := range vectors {
		if got := Sign(secret, v.method, v.target, v.ts, []byte(v.body)); got != v.want {
			t.Errorf("vector %d: got %s", i+1, got)
		}
	}
}
