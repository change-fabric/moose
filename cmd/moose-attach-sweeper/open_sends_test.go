package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"

	"github.com/change-fabric/moose/internal/email/attach/attachtest"
)

// fakeDynamo answers every DynamoDB call with an empty result and records
// the operations and tables it was asked about.
type fakeDynamo struct {
	mu    sync.Mutex
	calls []string
}

func (f *fakeDynamo) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var in struct {
		TableName string
		IndexName string
	}
	_ = json.NewDecoder(r.Body).Decode(&in)
	f.mu.Lock()
	f.calls = append(f.calls, r.Header.Get("X-Amz-Target")+" "+in.TableName+" "+in.IndexName)
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/x-amz-json-1.0")
	_, _ = w.Write([]byte(`{"Items":[],"Count":0}`))
}

// With MOOSE_DYNAMO_TABLE set, the handler's construction builds a send
// sweeper over that table, and one invocation uses it: the sweep lists its
// rows through the table's g1 index.
func TestATableBuildsTheSendSweeperTheInvocationUses(t *testing.T) {
	fake := &fakeDynamo{}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	t.Setenv("MOOSE_DYNAMO_TABLE", "moose-email-test")
	load := func(context.Context) (aws.Config, error) {
		return aws.Config{
			Region:       "us-east-1",
			BaseEndpoint: aws.String(srv.URL),
			Credentials:  credentials.NewStaticCredentialsProvider("test", "test", ""),
		}, nil
	}
	ss, err := openSendSweeper(context.Background(), quiet(), load)
	if err != nil || ss == nil {
		t.Fatalf("sweeper = %v, %v, want one built over the table", ss, err)
	}
	captureStdout(t, func() {
		err = invoke(context.Background(), quiet(), attachtest.NewMem(time.Now), steps{send: ss})
	})
	if err != nil {
		t.Fatalf("invoke: %v", err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	want := "DynamoDB_20120810.Query moose-email-test g1-index"
	for _, c := range fake.calls {
		if c == want {
			return
		}
	}
	t.Fatalf("dynamo calls = %q, want %q", fake.calls, want)
}
