package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/change-fabric/moose/internal/email/attach"
	"github.com/change-fabric/moose/internal/email/attach/attachtest"
	"github.com/change-fabric/moose/internal/email/sendflow"
)

var now = time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)

// captureStdout runs fn and returns what it printed.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	defer func() { os.Stdout = old }()
	fn()
	w.Close()
	b, _ := io.ReadAll(r)
	return string(b)
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestRunDeletesOldObjectsAndPublishesTheMetric(t *testing.T) {
	st := attachtest.NewMem(func() time.Time { return now })
	st.Seed("att/old", []byte("x"), now.Add(-2*time.Hour))
	st.Seed("att/new", []byte("y"), now.Add(-10*time.Minute))
	var err error
	out := captureStdout(t, func() { err = run(context.Background(), quiet(), st, func() time.Time { return now }) })
	if err != nil {
		t.Fatal(err)
	}
	if keys := strings.Join(st.Keys(), " "); keys != "att/new" {
		t.Fatalf("keys = %s", keys)
	}
	if !strings.Contains(out, `"OldestAttachmentAgeSeconds":600`) || !strings.Contains(out, `"Namespace":"Moose/Attachments"`) {
		t.Fatalf("metric line missing or wrong: %q", out)
	}
}

func TestRunFailsWhenADeleteFailsSoLambdaRetriesAndDeadLetters(t *testing.T) {
	st := attachtest.NewMem(func() time.Time { return now })
	st.Seed("att/stuck", []byte("x"), now.Add(-3*time.Hour))
	st.DeleteErr["att/stuck"] = errors.New("denied")
	var err error
	out := captureStdout(t, func() { err = run(context.Background(), quiet(), st, func() time.Time { return now }) })
	if err == nil {
		t.Fatal("want the failure returned")
	}
	// The stuck object still reaches the alarm as a 3 hour old object.
	if !strings.Contains(out, `"OldestAttachmentAgeSeconds":10800`) {
		t.Fatalf("metric %q", out)
	}
}

type brokenList struct{ attach.Store }

func (brokenList) List(context.Context, string, func(attach.Object) error) error {
	return errors.New("throttled")
}

func TestRunPublishesNoMetricWhenListingFails(t *testing.T) {
	var err error
	out := captureStdout(t, func() {
		err = run(context.Background(), quiet(), brokenList{attachtest.NewMem(time.Now)}, func() time.Time { return now })
	})
	if err == nil || strings.Contains(out, "OldestAttachmentAgeSeconds") {
		t.Fatalf("err=%v out=%q: a failed listing must not publish an age", err, out)
	}
}

type fakeSendSweeper struct {
	rep   sendflow.SweepReport
	err   error
	calls int
}

func (f *fakeSendSweeper) SweepSends(context.Context) (sendflow.SweepReport, error) {
	f.calls++
	return f.rep, f.err
}

func TestRunSendsRunsTheStepAndSurfacesItsFailure(t *testing.T) {
	if err := runSends(context.Background(), quiet(), nil); err != nil {
		t.Fatalf("a deployment without a send sweeper is not an error: %v", err)
	}
	ok := &fakeSendSweeper{rep: sendflow.SweepReport{Examined: 2, Cleaned: 1}}
	if err := runSends(context.Background(), quiet(), ok); err != nil || ok.calls != 1 {
		t.Fatalf("err %v calls %d", err, ok.calls)
	}
	bad := &fakeSendSweeper{err: errors.New("graph down")}
	if err := runSends(context.Background(), quiet(), bad); err == nil || !strings.Contains(err.Error(), "graph down") {
		t.Fatalf("err = %v, want the failure surfaced so Lambda retries", err)
	}
}

// s3Fake speaks the ListObjectsV2 and DeleteObject subset the sweeper uses, so
// the sweep runs through the real S3 store and the real AWS SDK. It pages at
// pageSize keys, the way S3 pages at 1000, and refuses to delete denyDelete.
type s3Fake struct {
	mu         sync.Mutex
	objs       map[string]time.Time
	pageSize   int
	denyDelete map[string]bool
	failList   bool
	listCalls  int
	deleted    []string
}

func (f *s3Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && r.URL.Query().Get("list-type") == "2":
		f.listCalls++
		if f.failList {
			http.Error(w, `<Error><Code>SlowDown</Code><Message>throttled</Message></Error>`, http.StatusServiceUnavailable)
			return
		}
		prefix, after := r.URL.Query().Get("prefix"), r.URL.Query().Get("continuation-token")
		var keys []string
		for k := range f.objs {
			if strings.HasPrefix(k, prefix) && k > after {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		truncated := len(keys) > f.pageSize
		if truncated {
			keys = keys[:f.pageSize]
		}
		var b strings.Builder
		fmt.Fprintf(&b, `<ListBucketResult><IsTruncated>%t</IsTruncated>`, truncated)
		if truncated {
			fmt.Fprintf(&b, `<NextContinuationToken>%s</NextContinuationToken>`, keys[len(keys)-1])
		}
		for _, k := range keys {
			fmt.Fprintf(&b, `<Contents><Key>%s</Key><LastModified>%s</LastModified></Contents>`, k, f.objs[k].UTC().Format("2006-01-02T15:04:05.000Z"))
		}
		b.WriteString(`</ListBucketResult>`)
		w.Header().Set("Content-Type", "application/xml")
		fmt.Fprint(w, b.String())
	case r.Method == http.MethodDelete:
		key := strings.TrimPrefix(r.URL.Path, "/bucket/")
		if f.denyDelete[key] {
			http.Error(w, `<Error><Code>AccessDenied</Code><Message>denied</Message></Error>`, http.StatusForbidden)
			return
		}
		delete(f.objs, key)
		f.deleted = append(f.deleted, key)
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "unexpected "+r.Method+" "+r.URL.String(), http.StatusTeapot)
	}
}

func (f *s3Fake) keys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for k := range f.objs {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func newS3Fake(t *testing.T, pageSize int) (*s3Fake, attach.Store) {
	t.Helper()
	f := &s3Fake{objs: map[string]time.Time{}, pageSize: pageSize, denyDelete: map[string]bool{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	c := s3.New(s3.Options{
		Region:                     "us-east-1",
		BaseEndpoint:               aws.String(srv.URL),
		UsePathStyle:               true,
		Credentials:                credentials.NewStaticCredentialsProvider("AKID", "SECRET", ""),
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
	})
	return f, attach.NewS3(c, "bucket", "")
}

func TestSweepOverS3DeletesOnlyExpiredObjectsAcrossPages(t *testing.T) {
	f, st := newS3Fake(t, 2)
	for i := 0; i < 5; i++ {
		f.objs[fmt.Sprintf("att/old%d", i)] = now.Add(-90 * time.Minute)
	}
	f.objs["att/edge"] = now.Add(-attach.MaxAge) // exactly one hour old stays
	f.objs["att/new"] = now.Add(-5 * time.Minute)
	f.objs["other/old"] = now.Add(-72 * time.Hour) // outside the prefix: never touched
	var err error
	out := captureStdout(t, func() { err = run(context.Background(), quiet(), st, func() time.Time { return now }) })
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.keys(), " "); got != "att/edge att/new other/old" {
		t.Fatalf("keys left = %s", got)
	}
	if f.listCalls < 3 {
		t.Fatalf("listCalls = %d, want the paginator to follow the continuation token", f.listCalls)
	}
	// The oldest object left is the one-hour-old edge.
	if !strings.Contains(out, `"OldestAttachmentAgeSeconds":3600`) || !strings.Contains(out, `"AttachmentsDeleted":5`) || !strings.Contains(out, `"AttachmentsRemaining":2`) {
		t.Fatalf("metric line %q", out)
	}
}

func TestSweepOverS3PartialDeleteFailureStillDeletesTheRestAndFails(t *testing.T) {
	f, st := newS3Fake(t, 10)
	f.objs["att/a"] = now.Add(-2 * time.Hour)
	f.objs["att/stuck"] = now.Add(-5 * time.Hour)
	f.objs["att/z"] = now.Add(-3 * time.Hour)
	f.denyDelete["att/stuck"] = true
	var err error
	out := captureStdout(t, func() { err = run(context.Background(), quiet(), st, func() time.Time { return now }) })
	if err == nil || !strings.Contains(err.Error(), "sweep incomplete") || !strings.Contains(err.Error(), "att/stuck") {
		t.Fatalf("err = %v, want the failed key named so Lambda retries", err)
	}
	if got := strings.Join(f.keys(), " "); got != "att/stuck" {
		t.Fatalf("keys left = %s, want only the undeletable one", got)
	}
	if !strings.Contains(out, `"OldestAttachmentAgeSeconds":18000`) || !strings.Contains(out, `"AttachmentsDeleted":2`) {
		t.Fatalf("metric line %q: the stuck object must still reach the alarm", out)
	}
}

func TestSweepOverS3ListFailurePublishesNothingAndDeletesNothing(t *testing.T) {
	f, st := newS3Fake(t, 10)
	f.objs["att/old"] = now.Add(-9 * time.Hour)
	f.failList = true
	var err error
	out := captureStdout(t, func() { err = run(context.Background(), quiet(), st, func() time.Time { return now }) })
	if err == nil || out != "" || len(f.deleted) != 0 {
		t.Fatalf("err=%v out=%q deleted=%v", err, out, f.deleted)
	}
}

func TestSweepOverEmptyBucketPublishesAZeroAge(t *testing.T) {
	_, st := newS3Fake(t, 10)
	var err error
	out := captureStdout(t, func() { err = run(context.Background(), quiet(), st, func() time.Time { return now }) })
	if err != nil || !strings.Contains(out, `"OldestAttachmentAgeSeconds":0`) {
		t.Fatalf("err=%v out=%q", err, out)
	}
}

func TestInvokeJoinsEveryStepFailure(t *testing.T) {
	_, st := newS3Fake(t, 10)
	buildErr := errors.New("approver secret: denied")
	bad := &fakeSendSweeper{err: errors.New("graph down")}
	var err error
	captureStdout(t, func() {
		err = invoke(context.Background(), quiet(), st, steps{send: bad, approvalsErr: buildErr})
	})
	if err == nil || !strings.Contains(err.Error(), "graph down") || !strings.Contains(err.Error(), "approver secret") {
		t.Fatalf("err = %v, want every step's failure", err)
	}
	if bad.calls != 1 {
		t.Fatalf("send step ran %d times", bad.calls)
	}
}

func TestOpenStoreBuildsAnS3StoreFromTheEnvironment(t *testing.T) {
	f := &s3Fake{objs: map[string]time.Time{"att/old": now.Add(-2 * time.Hour)}, pageSize: 10, denyDelete: map[string]bool{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	t.Setenv("AWS_ENDPOINT_URL", srv.URL)
	t.Setenv("AWS_ACCESS_KEY_ID", "AKID")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "SECRET")
	t.Setenv("AWS_REGION", "us-east-1")
	t.Setenv("AWS_CONFIG_FILE", os.DevNull)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", os.DevNull)
	st, err := openStore(context.Background(), "bucket")
	if err != nil {
		t.Fatal(err)
	}
	var seen []string
	if err := st.List(context.Background(), attach.Prefix, func(o attach.Object) error { seen = append(seen, o.Key); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || seen[0] != "att/old" {
		t.Fatalf("seen = %v", seen)
	}
}
