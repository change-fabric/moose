package attach_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/change-fabric/moose/internal/email/attach"
)

func pagedStore(t *testing.T, h http.HandlerFunc) *attach.S3 {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c := s3.New(s3.Options{
		Region: "us-east-1", BaseEndpoint: aws.String(srv.URL), UsePathStyle: true,
		Credentials:                credentials.NewStaticCredentialsProvider("AKID", "SECRET", ""),
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
	})
	return attach.NewS3(c, "bucket", "")
}

func TestS3ListFollowsEveryPage(t *testing.T) {
	var tokens []string
	st := pagedStore(t, func(w http.ResponseWriter, r *http.Request) {
		tok := r.URL.Query().Get("continuation-token")
		tokens = append(tokens, tok)
		if r.URL.Query().Get("prefix") != attach.Prefix {
			t.Errorf("prefix = %q", r.URL.Query().Get("prefix"))
		}
		switch tok {
		case "":
			fmt.Fprint(w, `<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>p2</NextContinuationToken><Contents><Key>att/a</Key><LastModified>2026-11-25T10:00:00.000Z</LastModified></Contents></ListBucketResult>`)
		case "p2":
			fmt.Fprint(w, `<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>p3</NextContinuationToken><Contents><Key>att/b</Key><LastModified>2026-11-25T10:01:00.000Z</LastModified></Contents></ListBucketResult>`)
		default:
			fmt.Fprint(w, `<ListBucketResult><IsTruncated>false</IsTruncated><Contents><Key>att/c</Key><LastModified>2026-11-25T10:02:00.000Z</LastModified></Contents></ListBucketResult>`)
		}
	})
	var keys []string
	if err := st.List(context.Background(), attach.Prefix, func(o attach.Object) error { keys = append(keys, o.Key); return nil }); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(keys) != "[att/a att/b att/c]" || fmt.Sprint(tokens) != "[ p2 p3]" {
		t.Fatalf("keys=%v tokens=%v", keys, tokens)
	}
}

func TestS3ListStopsAtTheFirstCallbackError(t *testing.T) {
	calls := 0
	st := pagedStore(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		fmt.Fprint(w, `<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>more</NextContinuationToken><Contents><Key>att/a</Key><LastModified>2026-11-25T10:00:00.000Z</LastModified></Contents><Contents><Key>att/b</Key><LastModified>2026-11-25T10:00:00.000Z</LastModified></Contents></ListBucketResult>`)
	})
	stop := errors.New("enough")
	seen := 0
	err := st.List(context.Background(), attach.Prefix, func(attach.Object) error { seen++; return stop })
	if !errors.Is(err, stop) || seen != 1 || calls != 1 {
		t.Fatalf("err=%v seen=%d calls=%d: a stopped walk must not fetch more pages", err, seen, calls)
	}
}

func TestS3ListSurfacesAServiceError(t *testing.T) {
	st := pagedStore(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `<Error><Code>AccessDenied</Code><Message>denied</Message></Error>`, http.StatusForbidden)
	})
	err := st.List(context.Background(), attach.Prefix, func(attach.Object) error { return nil })
	if err == nil {
		t.Fatal("want the listing error, not an empty bucket")
	}
}

func TestS3DeleteSurfacesAServiceError(t *testing.T) {
	st := pagedStore(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `<Error><Code>AccessDenied</Code><Message>denied</Message></Error>`, http.StatusForbidden)
	})
	if err := st.Delete(context.Background(), "att/x"); err == nil {
		t.Fatal("want the delete error")
	}
}

func TestS3PresignSignsALink(t *testing.T) {
	st := pagedStore(t, func(http.ResponseWriter, *http.Request) {})
	u, err := st.PresignGet(context.Background(), "att/x", time.Minute, "x.txt")
	if err != nil || u == "" {
		t.Fatalf("%q, %v", u, err)
	}
}
