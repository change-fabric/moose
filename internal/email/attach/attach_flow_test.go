package attach_test

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/email/attach"
	"github.com/change-fabric/moose/internal/email/attach/attachtest"
	"github.com/change-fabric/moose/internal/email/fake"
	"github.com/change-fabric/moose/internal/email/provider"
	"github.com/change-fabric/moose/internal/textextract"
)

// Gmail names an attachment by its MIME part id ("1.2.1"), and moose opens it
// by that id (#147). Each part id reaches its own bytes and its own object.
func TestPartIDsOpenTheirOwnFile(t *testing.T) {
	f := newFixture(t, textextract.Limits{})
	f.p.AddMessage(provider.Message{ID: "m1", From: provider.Address{Email: "a@x.com"}, Date: t0})
	f.p.AddAttachment("m1", provider.AttachmentMeta{ID: "1.2.1", Filename: "one.txt", MIMEType: "text/plain"}, []byte("first part"))
	f.p.AddAttachment("m1", provider.AttachmentMeta{ID: "1.3", Filename: "two.txt", MIMEType: "text/plain"}, []byte("second part"))
	one, err := f.svc.Fetch(context.Background(), f.p, "m1", "1.2.1")
	if err != nil {
		t.Fatal(err)
	}
	two, err := f.svc.Fetch(context.Background(), f.p, "m1", "1.3")
	if err != nil {
		t.Fatal(err)
	}
	if one.Text != "first part" || two.Text != "second part" || one.URL == two.URL || one.Meta.ID != "1.2.1" {
		t.Fatalf("one=%+v two=%+v", one, two)
	}
	if got, _ := f.st.Object("att/id1"); string(got) != "first part" {
		t.Fatalf("object id1 = %q", got)
	}
	// A part id of another message, and a prefix of a real one, are not found.
	for _, id := range []string{"1.2", "1", "1.2.1.1"} {
		if _, err := f.svc.Fetch(context.Background(), f.p, "m1", id); !errors.Is(err, provider.ErrNotFound) {
			t.Fatalf("part %q: err = %v, want not found", id, err)
		}
	}
}

func TestEveryObjectLivesUnderTheSweepPrefix(t *testing.T) {
	f := newFixture(t, textextract.Limits{})
	f.add("a.txt", "text/plain", []byte("hello"))
	if _, err := f.svc.Fetch(context.Background(), f.p, "m1", "a1"); err != nil {
		t.Fatal(err)
	}
	for _, k := range f.st.Keys() {
		if !strings.HasPrefix(k, attach.Prefix) {
			t.Fatalf("key %q is outside %q, so the sweeper would never delete it", k, attach.Prefix)
		}
	}
}

// A zero Service works: random ids, the real clock and the process extractor.
func TestZeroServiceDefaults(t *testing.T) {
	st := attachtest.NewMem(time.Now)
	svc := &attach.Service{Store: st}
	p := fake.New()
	p.AddMessage(provider.Message{ID: "m1", From: provider.Address{Email: "a@x.com"}, Date: t0})
	p.AddAttachment("m1", provider.AttachmentMeta{ID: "a1", Filename: "n.txt", MIMEType: "text/plain"}, []byte("plain words"))
	before := time.Now()
	res, err := svc.Fetch(context.Background(), p, "m1", "a1")
	if err != nil || res.Status != attach.StatusExtracted || res.Text != "plain words" {
		t.Fatalf("%+v, %v", res, err)
	}
	if !res.Expires.After(before.Add(attach.LinkTTL-time.Second)) || res.Expires.After(time.Now().Add(attach.LinkTTL+time.Second)) {
		t.Fatalf("expires %v is not one link lifetime from now", res.Expires)
	}
	keys := st.Keys()
	if len(keys) != 1 || !regexp.MustCompile(`^att/[0-9a-f]{32}$`).MatchString(keys[0]) {
		t.Fatalf("keys = %v, want one att/<128-bit hex id>", keys)
	}
	svc.Fetch(context.Background(), p, "m1", "a1")
	if k := st.Keys(); len(k) != 2 {
		t.Fatalf("two fetches share an object: %v", k)
	}
}

func TestEmptyTextFileReportsNoText(t *testing.T) {
	f := newFixture(t, textextract.Limits{})
	f.add("blank.txt", "text/plain", []byte("   \n"))
	res, err := f.svc.Fetch(context.Background(), f.p, "m1", "a1")
	if err != nil || res.Status != attach.StatusNoText || res.URL == "" {
		t.Fatalf("%+v, %v", res, err)
	}
}

func TestLongTextIsTruncatedAndStillLinked(t *testing.T) {
	f := newFixture(t, textextract.Limits{})
	f.add("big.txt", "text/plain", []byte(strings.Repeat("word ", attach.MaxText)))
	res, err := f.svc.Fetch(context.Background(), f.p, "m1", "a1")
	if err != nil || !res.Truncated || len(res.Text) > attach.MaxText || res.Status != attach.StatusExtracted || res.URL == "" {
		t.Fatalf("truncated=%v len=%d status=%s err=%v", res.Truncated, len(res.Text), res.Status, err)
	}
}

// The content type a sender claims never decides how the download behaves: the
// link is always an opaque file, named from a reduced ASCII form of the filename.
func TestDownloadNameIsReducedToSafeASCII(t *testing.T) {
	long := strings.Repeat("a", 300) + ".pdf"
	cases := []struct{ in, mime, want string }{
		{"report.pdf", "application/pdf", "report.pdf"},
		{"../../etc/passwd", "text/plain", "passwd"},
		{`C:\Users\me\Q3 report.txt`, "text/plain", "Q3_report.txt"},
		{"résumé.txt", "text/plain", "r_sum_.txt"},
		{`evil"; filename="x.exe`, "text/html", `evil___filename__x.exe`},
		{"line\r\nbreak.txt", "text/plain", "line__break.txt"},
		{"..", "text/plain", "attachment"},
		{"", "image/svg+xml", "attachment"},
		{".hidden", "text/plain", "hidden"},
		{long, "application/pdf", strings.Repeat("a", 100)},
	}
	for _, c := range cases {
		f := newFixture(t, textextract.Limits{})
		f.add(c.in, c.mime, []byte("body"))
		if _, err := f.svc.Fetch(context.Background(), f.p, "m1", "a1"); err != nil {
			t.Fatalf("%q: %v", c.in, err)
		}
		if f.st.LastDownloadName != c.want {
			t.Errorf("name %q -> %q, want %q", c.in, f.st.LastDownloadName, c.want)
		}
	}
}

func TestProviderFailureStoresNothing(t *testing.T) {
	f := newFixture(t, textextract.Limits{})
	f.add("a.txt", "text/plain", []byte("x"))
	f.p.Err = provider.ErrRateLimited
	if _, err := f.svc.Fetch(context.Background(), f.p, "m1", "a1"); !errors.Is(err, provider.ErrRateLimited) {
		t.Fatalf("err = %v", err)
	}
	if f.st.Puts() != 0 {
		t.Fatal("stored something when the provider failed")
	}
}
