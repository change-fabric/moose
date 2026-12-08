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

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

// fakeDynamo keeps items per pk sorted by sk, enough for PutItem and Query.
type fakeDynamo struct {
	mu    sync.Mutex
	items map[string][]map[string]types.AttributeValue
}

func (f *fakeDynamo) PutItem(_ context.Context, in *dynamodb.PutItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	pk := str(in.Item, "pk")
	f.items[pk] = append(f.items[pk], in.Item)
	return &dynamodb.PutItemOutput{}, nil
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

func newServer(t *testing.T) (*httptest.Server, *strings.Builder) {
	t.Helper()
	var logs strings.Builder
	clock := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	store := &Dynamo{Client: &fakeDynamo{items: map[string][]map[string]types.AttributeValue{}}, Table: "t",
		Now: func() time.Time { clock = clock.Add(time.Millisecond); return clock }}
	h := New(store, map[string]string{"patrick": patrickTok, "conner": connerTok, "short": "x"}, slog.New(slog.NewJSONHandler(&logs, nil)))
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv, &logs
}

func do(t *testing.T, method, target, tok, body string) (int, string, http.Header) {
	t.Helper()
	req, _ := http.NewRequest(method, target, strings.NewReader(body))
	if tok != "" {
		party := map[string]string{patrickTok: "patrick", connerTok: "conner"}[tok]
		if party == "" {
			party = "patrick"
		}
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		req.Header.Set("X-Inbox-Party", party)
		req.Header.Set("X-Inbox-Timestamp", ts)
		req.Header.Set("X-Inbox-Signature", Sign([]byte(tok), method, CanonicalTarget(req.URL), ts, []byte(body)))
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b), res.Header
}

func TestRejectsMissingWrongAndShortTokens(t *testing.T) {
	srv, _ := newServer(t)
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
	srv, logs := newServer(t)
	for _, subj := range []string{"one", "two", "three"} {
		if code, body, _ := do(t, "POST", srv.URL+"/messages/QA", patrickTok, `{"subject":"`+subj+`","body":"secret-body-`+subj+`"}`); code != 201 {
			t.Fatalf("send: %d %s", code, body)
		}
	}
	code, body, _ := do(t, "GET", srv.URL+"/messages/QA?limit=2", connerTok, "")
	if code != 200 || !strings.Contains(body, `"one"`) || strings.Contains(body, `"three"`) || !strings.Contains(body, `"from":"patrick"`) {
		t.Fatalf("first poll: %d %s", code, body)
	}
	cursor := body[strings.LastIndex(body, `"cursor":"`)+10:]
	cursor = cursor[:strings.Index(cursor, `"`)]
	_, body, _ = do(t, "GET", srv.URL+"/messages/QA?since="+url.QueryEscape(cursor), connerTok, "")
	if !strings.Contains(body, `"three"`) || strings.Contains(body, `"two"`) {
		t.Fatalf("second poll: %s", body)
	}
	if strings.Contains(logs.String(), "secret-body") || strings.Contains(logs.String(), patrickTok) {
		t.Fatal("logs carry message content or a token")
	}
}

func TestDocLatestVersionWins(t *testing.T) {
	srv, _ := newServer(t)
	if code, _, _ := do(t, "GET", srv.URL+"/docs/handoff", patrickTok, ""); code != 404 {
		t.Fatalf("missing doc: %d", code)
	}
	do(t, "PUT", srv.URL+"/docs/handoff", patrickTok, "v1 text")
	do(t, "PUT", srv.URL+"/docs/handoff", connerTok, "v2 text")
	code, body, hdr := do(t, "GET", srv.URL+"/docs/handoff", patrickTok, "")
	if code != 200 || body != "v2 text" || hdr.Get("X-Doc-Updated-By") != "conner" || hdr.Get("X-Doc-Version") == "" {
		t.Fatalf("latest doc: %d %q %v", code, body, hdr)
	}
}

func TestLimitsAndNames(t *testing.T) {
	srv, _ := newServer(t)
	big := strings.Repeat("a", MaxDocBytes+1)
	if code, _, _ := do(t, "PUT", srv.URL+"/docs/big", patrickTok, big); code != 413 {
		t.Errorf("oversize doc: %d", code)
	}
	if code, _, _ := do(t, "POST", srv.URL+"/messages/QA", patrickTok, `{"subject":"x","body":"`+strings.Repeat("a", MaxMessageBytes)+`"}`); code != 413 {
		t.Errorf("oversize message: %d", code)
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

func TestRejectsStaleTimestamp(t *testing.T) {
	srv, _ := newServer(t)
	req, _ := http.NewRequest("GET", srv.URL+"/whoami", nil)
	ts := strconv.FormatInt(time.Now().Add(-10*time.Minute).Unix(), 10)
	req.Header.Set("X-Inbox-Party", "patrick")
	req.Header.Set("X-Inbox-Timestamp", ts)
	req.Header.Set("X-Inbox-Signature", Sign([]byte(patrickTok), "GET", "/whoami", ts, nil))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 401 {
		t.Fatalf("stale request: %d", res.StatusCode)
	}
}

func TestQueryIsSigned(t *testing.T) {
	srv, _ := newServer(t)
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	sig := Sign([]byte(patrickTok), "GET", "/messages/QA?limit=5", ts, nil)
	send := func(target string) int {
		req, _ := http.NewRequest("GET", srv.URL+target, nil)
		req.Header.Set("X-Inbox-Party", "patrick")
		req.Header.Set("X-Inbox-Timestamp", ts)
		req.Header.Set("X-Inbox-Signature", sig)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	if code := send("/messages/QA?limit=5"); code != 200 {
		t.Fatalf("signed query: %d", code)
	}
	if code := send("/messages/QA?limit=6"); code != 401 {
		t.Fatalf("tampered query: %d", code)
	}
	if code := send("/messages/QA"); code != 401 {
		t.Fatalf("dropped query: %d", code)
	}
}

func TestCanonicalTargetSortsKeys(t *testing.T) {
	u, _ := url.Parse("/messages/QA?since=a%23b&limit=5")
	if got := CanonicalTarget(u); got != "/messages/QA?limit=5&since=a%23b" {
		t.Fatalf("canonical: %q", got)
	}
}
