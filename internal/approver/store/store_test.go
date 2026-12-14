package store_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awsdynamodb "github.com/aws/aws-sdk-go-v2/service/dynamodb"

	"github.com/change-fabric/moose/internal/accounts/envelope"
	estore "github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/accounts/store/dynamo"
	"github.com/change-fabric/moose/internal/accounts/store/sqlite"
	"github.com/change-fabric/moose/internal/approver/receipt"
	"github.com/change-fabric/moose/internal/approver/store"
)

// t0 tracks the wall clock: rows carry ttl stamps derived from it, and
// DynamoDB Local's ttl reaper deletes rows whose stamp is already past.
var t0 = time.Now().UTC().Truncate(time.Second)

// clock is a settable clock shared by a store and its test.
type clock struct{ t atomic.Int64 }

func (c *clock) now() time.Time      { return time.Unix(c.t.Load(), 0).UTC() }
func (c *clock) set(t time.Time)     { c.t.Store(t.Unix()) }
func (c *clock) add(d time.Duration) { c.t.Add(int64(d / time.Second)) }

type env struct {
	st  *store.Store
	b   estore.Backend
	clk *clock
}

func sealer(t *testing.T) envelope.Sealer {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	s, err := envelope.NewLocal(key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// backends runs fn against SQLite and, when MOOSE_DYNAMO_ENDPOINT is set
// (make test-store), against DynamoDB local too.
func backends(t *testing.T, fn func(t *testing.T, e env)) {
	t.Run("sqlite", func(t *testing.T) {
		b, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "approver.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = b.Close() })
		clk := &clock{}
		clk.set(t0)
		fn(t, env{store.NewWithClock(b, sealer(t), clk.now), b, clk})
	})
	t.Run("dynamodb", func(t *testing.T) {
		endpoint := os.Getenv("MOOSE_DYNAMO_ENDPOINT")
		if endpoint == "" {
			t.Skip("MOOSE_DYNAMO_ENDPOINT not set; run make test-store")
		}
		c := awsdynamodb.New(awsdynamodb.Options{
			Region: "us-east-1", BaseEndpoint: aws.String(endpoint),
			Credentials: credentials.NewStaticCredentialsProvider("local", "local", ""),
		})
		var rnd [6]byte
		_, _ = rand.Read(rnd[:])
		table := "moose-approver-test-" + hex.EncodeToString(rnd[:])
		if err := dynamo.CreateTable(context.Background(), c, table); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_, _ = c.DeleteTable(context.Background(), &awsdynamodb.DeleteTableInput{TableName: aws.String(table)})
		})
		b := dynamo.New(c, table)
		clk := &clock{}
		clk.set(t0)
		fn(t, env{store.NewWithClock(b, sealer(t), clk.now), b, clk})
	})
}

func signer(t *testing.T) *receipt.LocalSigner {
	s, err := receipt.GenerateLocalSigner()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func mkReq(id, key, kind string, now time.Time) store.Request {
	payload := json.RawMessage(`{"account_id":"acc_1","from_address":"a@x.example","owner":"pat"}`)
	return store.Request{
		ID: id, Owner: "pat", Kind: kind, IdempotencyKey: key, AccountID: "acc_1", FromAddress: "a@x.example",
		PayloadSHA256: "sha-" + id, Payload: payload, Created: now, Expires: now.Add(store.RequestLifetime),
	}
}

func signFn(t *testing.T, s receipt.Signer, now time.Time) func(store.Request) (receipt.Receipt, error) {
	return func(r store.Request) (receipt.Receipt, error) {
		return receipt.Sign(context.Background(), s, receipt.Body{
			RequestID: r.ID, Kind: r.Kind, PayloadSHA256: r.PayloadSHA256,
			ApprovedAt: now, ExpiresAt: now.Add(store.ReceiptLifetime), RPID: "moose.example.org",
		})
	}
}

func create(t *testing.T, e env, id, key, kind string) store.Request {
	t.Helper()
	r, created, err := e.st.CreateRequest(context.Background(), mkReq(id, key, kind, e.clk.now()), []byte(`{"secret":"PREVIEW-BODY-TEXT"}`))
	if err != nil || !created {
		t.Fatalf("CreateRequest %s: created=%v err=%v", id, created, err)
	}
	return r
}

func hasPreview(t *testing.T, e env, id string) bool {
	t.Helper()
	ok, err := e.st.HasPreview(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

func TestCreateIsIdempotentByKey(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		ctx := context.Background()
		first := create(t, e, "apr_1", "key-1", "email-send")
		dup := mkReq("apr_2", "key-1", "email-send", e.clk.now())
		dup.PayloadSHA256 = first.PayloadSHA256
		again, created, err := e.st.CreateRequest(ctx, dup, []byte("x"))
		if err != nil || created {
			t.Fatalf("repeat: created=%v err=%v, want the existing request", created, err)
		}
		if again.ID != first.ID {
			t.Fatalf("repeat returned %s, want %s", again.ID, first.ID)
		}
		if _, err := e.st.GetRequest(ctx, "apr_2"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("a duplicate request row was written: %v", err)
		}
		other := mkReq("apr_3", "key-1", "email-send", e.clk.now())
		other.PayloadSHA256 = "different"
		if _, _, err := e.st.CreateRequest(ctx, other, []byte("x")); !errors.Is(err, store.ErrIdempotencyReuse) {
			t.Fatalf("same key, other payload: err = %v, want ErrIdempotencyReuse", err)
		}
	})
}

func TestPreviewIsSealedAndHasShortTTL(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		ctx := context.Background()
		r := create(t, e, "apr_1", "k", "email-send")
		it, ok, err := e.b.Get(ctx, "REQ#apr_1", "PREVIEW")
		if err != nil || !ok {
			t.Fatalf("preview row: ok=%v err=%v", ok, err)
		}
		if bytes.Contains(it.Data, []byte("PREVIEW-BODY-TEXT")) {
			t.Fatal("the preview is stored in the clear")
		}
		if max := r.Created.Add(24 * time.Hour); it.TTL.After(max) || it.TTL.IsZero() {
			t.Fatalf("preview ttl = %v, want at most %v", it.TTL, max)
		}
		meta, _, _ := e.b.Get(ctx, "REQ#apr_1", "META")
		if bytes.Contains(meta.Data, []byte("PREVIEW-BODY-TEXT")) {
			t.Fatal("the request row carries preview content")
		}
		got, err := e.st.Preview(ctx, r)
		if err != nil || string(got) != `{"secret":"PREVIEW-BODY-TEXT"}` {
			t.Fatalf("Preview = %q, %v", got, err)
		}
	})
}

func TestPreviewDeletedOnDenyExpiryAndConsume(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		ctx := context.Background()
		sg := signer(t)

		create(t, e, "apr_deny", "k1", "email-send")
		if _, err := e.st.Deny(ctx, "apr_deny", e.clk.now()); err != nil {
			t.Fatal(err)
		}
		if hasPreview(t, e, "apr_deny") {
			t.Error("preview survived deny")
		}

		create(t, e, "apr_exp", "k2", "email-send")
		create(t, e, "apr_exp_lazy", "k2b", "email-send")
		create(t, e, "apr_use", "k3", "email-send")
		if _, err := e.st.Approve(ctx, "apr_use", e.clk.now(), false, signFn(t, sg, e.clk.now())); err != nil {
			t.Fatal(err)
		}
		if !hasPreview(t, e, "apr_use") {
			t.Error("preview must survive approval until the request is consumed")
		}
		if _, err := e.st.Consume(ctx, "apr_use", "claimant", e.clk.now()); err != nil {
			t.Fatal(err)
		}
		if hasPreview(t, e, "apr_use") {
			t.Error("preview survived consume")
		}

		e.clk.add(store.RequestLifetime + time.Second)
		// The sweep finds the unread one; a read finds the other.
		res, err := e.st.Sweep(ctx, "pat", e.clk.now())
		if err != nil {
			t.Fatal(err)
		}
		if res.Expired != 2 {
			t.Fatalf("sweep expired %d, want 2", res.Expired)
		}
		for _, id := range []string{"apr_exp", "apr_exp_lazy"} {
			if hasPreview(t, e, id) {
				t.Errorf("preview of %s survived expiry", id)
			}
			if r, _ := e.st.GetRequest(ctx, id); r.Status != store.StatusExpired {
				t.Errorf("%s status = %s, want expired", id, r.Status)
			}
		}
	})
}

func TestFreshExpiresLazily(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		ctx := context.Background()
		create(t, e, "apr_1", "k", "email-send")
		r, err := e.st.Fresh(ctx, "apr_1", e.clk.now().Add(store.RequestLifetime-time.Second))
		if err != nil || r.Status != store.StatusPending {
			t.Fatalf("just before expiry: %s, %v", r.Status, err)
		}
		r, err = e.st.Fresh(ctx, "apr_1", e.clk.now().Add(store.RequestLifetime))
		if err != nil || r.Status != store.StatusExpired {
			t.Fatalf("at expiry: %s, %v", r.Status, err)
		}
		if hasPreview(t, e, "apr_1") {
			t.Fatal("preview survived expiry")
		}
		if _, err := e.st.Approve(ctx, "apr_1", e.clk.now(), false, signFn(t, signer(t), e.clk.now())); err == nil {
			t.Fatal("an expired request was approved")
		}
	})
}

func TestStatusTransitions(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		ctx := context.Background()
		sg := signer(t)
		now := e.clk.now()

		create(t, e, "apr_1", "k", "email-send")
		if _, err := e.st.Consume(ctx, "apr_1", "c", now); !errors.Is(err, store.ErrInvalidTransition) {
			t.Fatalf("consume while pending: %v", err)
		}
		if _, err := e.st.Approve(ctx, "apr_1", now, false, signFn(t, sg, now)); err != nil {
			t.Fatal(err)
		}
		if _, err := e.st.Approve(ctx, "apr_1", now, false, signFn(t, sg, now)); !errors.Is(err, store.ErrInvalidTransition) {
			t.Fatalf("approve twice: %v", err)
		}
		if _, err := e.st.Deny(ctx, "apr_1", now); !errors.Is(err, store.ErrInvalidTransition) {
			t.Fatalf("deny after approve: %v", err)
		}
		r, _ := e.st.GetRequest(ctx, "apr_1")
		if r.Receipt == nil || r.Receipt.Body.PayloadSHA256 != r.PayloadSHA256 {
			t.Fatalf("approved request has no matching receipt: %+v", r.Receipt)
		}
		if _, err := e.st.Consume(ctx, "apr_1", "c", now); err != nil {
			t.Fatal(err)
		}
		if _, err := e.st.Consume(ctx, "apr_1", "other", now); !errors.Is(err, store.ErrAlreadyConsumed) {
			t.Fatalf("second consume by another claimant: %v", err)
		}
		if _, err := e.st.Consume(ctx, "apr_1", "", now); !errors.Is(err, store.ErrAlreadyConsumed) {
			t.Fatalf("second consume without a claimant: %v", err)
		}
		if r, err := e.st.Consume(ctx, "apr_1", "c", now); err != nil || r.Status != store.StatusConsumed {
			t.Fatalf("same claimant again must succeed: %v %v", r.Status, err)
		}

		create(t, e, "apr_2", "k2", "email-send")
		if _, err := e.st.Deny(ctx, "apr_2", now); err != nil {
			t.Fatal(err)
		}
		if _, err := e.st.Approve(ctx, "apr_2", now, false, signFn(t, sg, now)); !errors.Is(err, store.ErrInvalidTransition) {
			t.Fatalf("approve after deny: %v", err)
		}
	})
}

func TestConsumeRefusesLapsedApproval(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		ctx := context.Background()
		now := e.clk.now()
		create(t, e, "apr_1", "k", "email-send")
		if _, err := e.st.Approve(ctx, "apr_1", now, false, signFn(t, signer(t), now)); err != nil {
			t.Fatal(err)
		}
		if _, err := e.st.Consume(ctx, "apr_1", "c", now.Add(store.ReceiptLifetime)); !errors.Is(err, store.ErrExpired) {
			t.Fatalf("consume after the receipt lapsed: %v", err)
		}
		e.clk.add(store.ReceiptLifetime + time.Second)
		res, err := e.st.Sweep(ctx, "pat", e.clk.now())
		if err != nil || res.PreviewsDeleted != 1 || hasPreview(t, e, "apr_1") {
			t.Fatalf("sweep of a lapsed approval: %+v, %v, preview=%v", res, err, hasPreview(t, e, "apr_1"))
		}
	})
}

func TestApproveNeedsRecordedFromTap(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		ctx := context.Background()
		now := e.clk.now()
		create(t, e, "apr_1", "k", "email-send")
		if _, err := e.st.Approve(ctx, "apr_1", now, true, signFn(t, signer(t), now)); !errors.Is(err, store.ErrNeedsFromConfirm) {
			t.Fatalf("approve without the tap: %v", err)
		}
		if r, _ := e.st.GetRequest(ctx, "apr_1"); r.Status != store.StatusPending || r.Receipt != nil {
			t.Fatalf("a refused approval changed the request: %+v", r)
		}
		first, err := confirmFrom(e, "apr_1", "chal-1", now, nil)
		if err != nil || first.FromConfirmedAt == nil {
			t.Fatalf("confirm: %v %v", first.FromConfirmedAt, err)
		}
		again, err := confirmFrom(e, "apr_1", "chal-2", now.Add(time.Minute), nil)
		if err != nil || !again.FromConfirmedAt.Equal(*first.FromConfirmedAt) {
			t.Fatalf("a second confirmation moved the recorded time: %v vs %v", again.FromConfirmedAt, first.FromConfirmedAt)
		}
		if _, err := e.st.Approve(ctx, "apr_1", now, true, signFn(t, signer(t), now)); err != nil {
			t.Fatal(err)
		}
	})
}

func TestChallengeIsSingleUse(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		ctx := context.Background()
		c := store.Challenge{Hash: store.Hash("chal"), Purpose: "approve", Owner: "pat", RequestID: "apr_1", PayloadSHA256: "p", Session: json.RawMessage(`{}`), Expires: e.clk.now().Add(store.ChallengeTTL)}
		if err := e.st.PutChallenge(ctx, c); err != nil {
			t.Fatal(err)
		}
		var ok, notFound atomic.Int32
		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				got, err := e.st.TakeChallenge(ctx, c.Hash, e.clk.now())
				switch {
				case err == nil && got.RequestID == "apr_1":
					ok.Add(1)
				case errors.Is(err, store.ErrNotFound):
					notFound.Add(1)
				default:
					t.Errorf("TakeChallenge: %v", err)
				}
			}()
		}
		wg.Wait()
		if ok.Load() != 1 || notFound.Load() != 7 {
			t.Fatalf("8 concurrent takes: %d succeeded, %d not found; want exactly 1", ok.Load(), notFound.Load())
		}
	})
}

func TestChallengeExpires(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		ctx := context.Background()
		c := store.Challenge{Hash: store.Hash("chal"), Purpose: "approve", Owner: "pat", RequestID: "apr_1", Session: json.RawMessage(`{}`), Expires: e.clk.now().Add(store.ChallengeTTL)}
		_ = e.st.PutChallenge(ctx, c)
		if _, err := e.st.TakeChallenge(ctx, c.Hash, c.Expires); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("expired challenge: %v", err)
		}
	})
}

func TestEnrollTokenIsHashedSingleUseAndExpires(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		ctx := context.Background()
		now := e.clk.now()
		tok := store.NewToken()
		if err := e.st.CreateEnrollToken(ctx, store.EnrollToken{Hash: store.Hash(tok), Owner: "pat", Expires: now.Add(store.EnrollTTL)}); err != nil {
			t.Fatal(err)
		}
		raw, ok, _ := e.b.Get(ctx, "ENROLL#"+store.Hash(tok), "META")
		if !ok || bytes.Contains(raw.Data, []byte(tok)) {
			t.Fatalf("token row: ok=%v, or it holds the token in the clear", ok)
		}
		if _, err := e.st.PeekEnrollToken(ctx, store.Hash(tok), now); err != nil {
			t.Fatal(err)
		}
		cred := store.Credential{Owner: "pat", ID: "cred1", Data: json.RawMessage(`{}`), Created: now}
		var wins atomic.Int32
		var wg sync.WaitGroup
		for i := range 6 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				c := cred
				c.ID = "cred" + string(rune('a'+i))
				if err := e.st.RedeemEnrollToken(ctx, store.Hash(tok), now, c); err == nil {
					wins.Add(1)
				}
			}()
		}
		wg.Wait()
		if wins.Load() != 1 {
			t.Fatalf("%d concurrent redemptions won, want exactly 1", wins.Load())
		}
		if err := e.st.RedeemEnrollToken(ctx, store.Hash(tok), now, cred); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("token reuse: %v", err)
		}
		if creds, _ := e.st.ListCredentials(ctx, "pat"); len(creds) != 1 {
			t.Fatalf("%d credentials stored, want 1", len(creds))
		}

		tok2 := store.NewToken()
		_ = e.st.CreateEnrollToken(ctx, store.EnrollToken{Hash: store.Hash(tok2), Owner: "pat", Expires: now.Add(store.EnrollTTL)})
		if _, err := e.st.PeekEnrollToken(ctx, store.Hash(tok2), now.Add(store.EnrollTTL)); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("expired token peeked: %v", err)
		}
		if err := e.st.RedeemEnrollToken(ctx, store.Hash(tok2), now.Add(store.EnrollTTL), store.Credential{Owner: "pat", ID: "late"}); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("expired token redeemed: %v", err)
		}
	})
}

func TestApproveBatchApprovesKeptAndDeniesDropped(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		ctx := context.Background()
		now := e.clk.now()
		for _, id := range []string{"apr_a", "apr_b", "apr_c"} {
			create(t, e, id, "k-"+id, "email-send")
		}
		create(t, e, "apr_batch", "kb", "email-send-batch")
		if _, err := confirmFrom(e, "apr_batch", "chal-batch", now, nil); err != nil {
			t.Fatal(err)
		}
		_, err := e.st.ApproveBatch(ctx, "apr_batch", now, []string{"apr_a", "apr_c"}, []string{"apr_b"},
			func(store.Request) ([]byte, string, error) { return []byte(`{"final":true}`), "final-sha", nil },
			signFn(t, signer(t), now))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := e.st.GetRequest(ctx, "apr_batch")
		if b.Status != store.StatusApproved || b.PayloadSHA256 != "final-sha" || b.OrigPayloadSHA256 != "sha-apr_batch" || b.Receipt.Body.PayloadSHA256 != "final-sha" {
			t.Fatalf("batch after approval: %+v", b)
		}
		for id, want := range map[string]string{"apr_a": store.StatusApproved, "apr_b": store.StatusDenied, "apr_c": store.StatusApproved} {
			r, _ := e.st.GetRequest(ctx, id)
			if r.Status != want || r.BatchID != "apr_batch" {
				t.Errorf("%s: status %s batch %q, want %s via apr_batch", id, r.Status, r.BatchID, want)
			}
		}
		if hasPreview(t, e, "apr_b") {
			t.Error("a dropped item kept its preview")
		}
		// Each kept item is consumed on its own.
		if _, err := e.st.Consume(ctx, "apr_a", "claim-a", now); err != nil {
			t.Fatal(err)
		}
		if r, _ := e.st.GetRequest(ctx, "apr_c"); r.Status != store.StatusApproved {
			t.Fatalf("consuming one item changed another: %s", r.Status)
		}
	})
}

func TestApproveBatchIsAtomic(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		ctx := context.Background()
		now := e.clk.now()
		create(t, e, "apr_a", "ka", "email-send")
		create(t, e, "apr_batch", "kb", "email-send-batch")
		_, _ = confirmFrom(e, "apr_batch", "chal-batch", now, nil)
		// One item was already decided elsewhere.
		create(t, e, "apr_b", "kb2", "email-send")
		_, _ = e.st.Deny(ctx, "apr_b", now)
		_, err := e.st.ApproveBatch(ctx, "apr_batch", now, []string{"apr_a", "apr_b"}, nil,
			func(store.Request) ([]byte, string, error) { return []byte(`{}`), "s", nil }, signFn(t, signer(t), now))
		if err == nil {
			t.Fatal("a batch with a decided item was approved")
		}
		for _, id := range []string{"apr_a", "apr_batch"} {
			if r, _ := e.st.GetRequest(ctx, id); r.Status != store.StatusPending {
				t.Errorf("%s moved to %s although the batch failed", id, r.Status)
			}
		}
	})
}

func TestListOpenReturnsOnlyPendingAndApproved(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		ctx := context.Background()
		now := e.clk.now()
		create(t, e, "apr_p", "k1", "email-send")
		create(t, e, "apr_d", "k2", "email-send")
		create(t, e, "apr_a", "k3", "email-send")
		_, _ = e.st.Deny(ctx, "apr_d", now)
		_, _ = e.st.Approve(ctx, "apr_a", now, false, signFn(t, signer(t), now))
		open, err := e.st.ListOpen(ctx, "pat")
		if err != nil || len(open) != 2 {
			t.Fatalf("ListOpen = %d rows, %v; want pending and approved only", len(open), err)
		}
		if other, _ := e.st.ListOpen(ctx, "someone-else"); len(other) != 0 {
			t.Fatal("ListOpen leaked another owner's requests")
		}
	})
}

// confirmFrom records the FROM confirmation the way begin does: in the write
// that stores an approve challenge.
func confirmFrom(e env, id, chal string, now time.Time, check func(store.Request) error) (store.Request, error) {
	if check == nil {
		check = func(store.Request) error { return nil }
	}
	return e.st.PutChallengeConfirmingFrom(context.Background(), store.Challenge{
		Hash: chal, Purpose: "approve", Owner: "pat", RequestID: id, PayloadSHA256: "x", Expires: now.Add(store.ChallengeTTL),
	}, now, check)
}

// The confirmation and the challenge are one write: a refused check records no
// confirmation and stores no challenge, and an accepted one does both.
func TestPutChallengeConfirmingFromIsAtomic(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		ctx := context.Background()
		now := e.clk.now()
		create(t, e, "apr_1", "k", "email-send")
		errStale := errors.New("stale")
		if _, err := confirmFrom(e, "apr_1", "chal-no", now, func(store.Request) error { return errStale }); !errors.Is(err, errStale) {
			t.Fatalf("a refused check: %v", err)
		}
		if r, _ := e.st.GetRequest(ctx, "apr_1"); r.FromConfirmedAt != nil {
			t.Fatal("a refused begin recorded the FROM confirmation")
		}
		if _, err := e.st.TakeChallenge(ctx, "chal-no", now); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("a refused begin stored a challenge: %v", err)
		}
		if _, err := confirmFrom(e, "apr_1", "chal-yes", now, nil); err != nil {
			t.Fatal(err)
		}
		if r, _ := e.st.GetRequest(ctx, "apr_1"); r.FromConfirmedAt == nil {
			t.Fatal("an accepted begin did not record the FROM confirmation")
		}
		if c, err := e.st.TakeChallenge(ctx, "chal-yes", now); err != nil || c.RequestID != "apr_1" {
			t.Fatalf("an accepted begin stored no challenge: %+v %v", c, err)
		}
	})
}

// ---- history, outcomes and the sealed request row (D1, A8, A12, A13) ----

const (
	payloadMarker = "PAYLOAD-MARKER-rcpt@secret.example"
	previewMarker = "PREVIEW-MARKER-body-text"
)

// createMarked creates a request whose payload and preview carry known markers.
func createMarked(t *testing.T, e env, id, key, kind string, created time.Time) store.Request {
	t.Helper()
	r := mkReq(id, key, kind, created)
	r.Payload = json.RawMessage(`{"account_id":"acc_1","owner":"pat","recipients":["` + payloadMarker + `"]}`)
	pv := `{"color":"#4269B1","pattern":"dots","message":{"body":"` + previewMarker + `"}}`
	got, ok, err := e.st.CreateRequest(context.Background(), r, []byte(pv))
	if err != nil || !ok {
		t.Fatalf("CreateRequest %s: created=%v err=%v", id, ok, err)
	}
	return got
}

// rawRows returns every raw item of the table.
func rawRows(t *testing.T, e env) []estore.Item {
	t.Helper()
	var out []estore.Item
	if err := e.b.Scan(context.Background(), "", func(it estore.Item) error { out = append(out, it); return nil }); err != nil {
		t.Fatal(err)
	}
	return out
}

func assertNoMarker(t *testing.T, e env, why string, markers ...string) {
	t.Helper()
	for _, it := range rawRows(t, e) {
		for _, m := range markers {
			if bytes.Contains(it.Data, []byte(m)) {
				t.Errorf("%s: row %s/%s holds %q in the clear", why, it.PK, it.SK, m)
			}
		}
	}
}

// legacyFrom turns a request made by the current code into the row shape that
// was written before Deploy 1: the content back in the request row, and none of
// the history, owner queue or metadata rows that did not exist yet.
func legacyFrom(t *testing.T, e env, id string) {
	t.Helper()
	ctx := context.Background()
	it, ok, err := e.b.Get(ctx, "REQ#"+id, "META")
	if err != nil || !ok {
		t.Fatalf("legacy %s: %v %v", id, ok, err)
	}
	var row map[string]any
	if err := json.Unmarshal(it.Data, &row); err != nil {
		t.Fatal(err)
	}
	row["payload"] = json.RawMessage(`{"account_id":"acc_1","owner":"pat","recipients":["` + payloadMarker + `"]}`)
	delete(row, "account_color")
	delete(row, "account_pattern")
	it.Data, it.Ver = mustJSON(t, row), it.Ver+1
	ops := []estore.Op{{Kind: estore.OpPut, Item: it}}
	for _, prefix := range []string{"HIST#", "OWNQ#"} {
		if err := e.b.Scan(ctx, prefix, func(h estore.Item) error {
			ops = append(ops, estore.Op{Kind: estore.OpDelete, Item: estore.Item{PK: h.PK, SK: h.SK}})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.b.Transact(ctx, ops); err != nil {
		t.Fatal(err)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestHistoryContentSealedNoPlaintext(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		ctx := context.Background()
		r := createMarked(t, e, "apr_1", "k", "email-send", e.clk.now())
		assertNoMarker(t, e, "after create", payloadMarker, previewMarker)

		payload, preview, err := e.st.HistoryContent(ctx, r)
		if err != nil || !bytes.Contains(payload, []byte(payloadMarker)) || !bytes.Contains(preview, []byte(previewMarker)) {
			t.Fatalf("HistoryContent = %q, %q, %v; want the sealed payload and preview", payload, preview, err)
		}
		// The content outlives the live preview: deny deletes the preview row only.
		if _, err := e.st.Deny(ctx, "apr_1", e.clk.now()); err != nil {
			t.Fatal(err)
		}
		if hasPreview(t, e, "apr_1") {
			t.Fatal("the live preview survived deny")
		}
		if _, preview, err = e.st.HistoryContent(ctx, r); err != nil || !bytes.Contains(preview, []byte(previewMarker)) {
			t.Fatalf("history content after deny = %q, %v", preview, err)
		}
		assertNoMarker(t, e, "after deny", payloadMarker, previewMarker)

		hist, err := e.st.History(ctx, "pat")
		if err != nil || len(hist) != 1 || hist[0].Status != store.StatusDenied || hist[0].Color != "#4269B1" || hist[0].Pattern != "dots" {
			t.Fatalf("History = %+v, %v", hist, err)
		}
		if js, _ := json.Marshal(hist); bytes.Contains(js, []byte("secret.example")) || bytes.Contains(js, []byte(previewMarker)) {
			t.Fatalf("a metadata row carries content: %s", js)
		}
		hydrated, err := e.st.Hydrate(ctx, mustGet(t, e, "apr_1"))
		if err != nil || !bytes.Contains(hydrated.Payload, []byte(payloadMarker)) {
			t.Fatalf("Hydrate of a sealed row = %q, %v", hydrated.Payload, err)
		}
	})
}

func mustGet(t *testing.T, e env, id string) store.Request {
	t.Helper()
	r, err := e.st.GetRequest(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestHistoryTTLFollowsConfig(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		ctx := context.Background()
		ttls := func() (content, meta time.Time) {
			for _, it := range rawRows(t, e) {
				switch {
				case it.PK == "HIST#pat" && strings.HasPrefix(it.SK, "C#"):
					content = it.TTL
				case it.PK == "HIST#pat" && strings.HasPrefix(it.SK, "M#"):
					meta = it.TTL
				}
			}
			return
		}
		r := createMarked(t, e, "apr_default", "k0", "email-send", e.clk.now())
		content, meta := ttls()
		if want := r.Created.Add(90 * 24 * time.Hour); !content.Equal(want) {
			t.Errorf("default content ttl = %v, want created+90d %v", content, want)
		}
		if want := r.Created.Add(365 * 24 * time.Hour); !meta.Equal(want) {
			t.Errorf("default metadata ttl = %v, want created+365d %v", meta, want)
		}

		e.st.WithRetention(10*24*time.Hour, 20*24*time.Hour)
		r2 := createMarked(t, e, "apr_cfg", "k1", "email-send", e.clk.now().Add(time.Second))
		var c2, m2 time.Time
		for _, it := range rawRows(t, e) {
			if it.PK == "HIST#pat" && strings.Contains(it.SK, "#apr_cfg") {
				if strings.HasPrefix(it.SK, "C#") {
					c2 = it.TTL
				} else {
					m2 = it.TTL
				}
			}
		}
		if want := r2.Created.Add(10 * 24 * time.Hour); !c2.Equal(want) {
			t.Errorf("configured content ttl = %v, want %v", c2, want)
		}
		if want := r2.Created.Add(20 * 24 * time.Hour); !m2.Equal(want) {
			t.Errorf("configured metadata ttl = %v, want %v", m2, want)
		}
		// The live preview keeps its own 24 hour cap whatever history keeps.
		if it, _, _ := e.b.Get(ctx, "REQ#apr_cfg", "PREVIEW"); it.TTL.After(r2.Created.Add(24 * time.Hour)) {
			t.Errorf("the live preview ttl = %v exceeds 24h", it.TTL)
		}

		// Readers check expiry: TTL deletion can lag by up to 48 hours.
		e.clk.add(10*24*time.Hour + time.Hour)
		if _, _, err := e.st.HistoryContent(ctx, r2); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("content past content_days = %v, want ErrNotFound", err)
		}
		hist, err := e.st.History(ctx, "pat")
		if err != nil || len(hist) != 2 {
			t.Fatalf("metadata is still within metadata_days: %d rows, %v", len(hist), err)
		}
		e.clk.add(11 * 24 * time.Hour)
		hist, _ = e.st.History(ctx, "pat")
		for _, h := range hist {
			if h.ID == "apr_cfg" {
				t.Errorf("metadata past metadata_days is still listed: %+v", h)
			}
		}
	})
}

func TestRequestRowHoldsNoContent(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		ctx := context.Background()
		now := e.clk.now()
		sg := signer(t)
		check := func(why string) {
			t.Helper()
			for _, it := range rawRows(t, e) {
				if strings.HasPrefix(it.PK, "REQ#") && it.SK == "META" || strings.HasPrefix(it.PK, "OWNQ#") {
					var row map[string]any
					if err := json.Unmarshal(it.Data, &row); err != nil {
						t.Fatal(err)
					}
					if _, has := row["payload"]; has {
						t.Errorf("%s: %s/%s has a payload field", why, it.PK, it.SK)
					}
				}
			}
			assertNoMarker(t, e, why, payloadMarker, previewMarker)
		}
		createMarked(t, e, "apr_a", "ka", "email-send", now)
		createMarked(t, e, "apr_b", "kb", "email-send", now)
		createMarked(t, e, "apr_batch", "kbatch", "email-send-batch", now)
		check("pending")
		if _, err := confirmFrom(e, "apr_batch", "chal-1", now, nil); err != nil {
			t.Fatal(err)
		}
		check("confirmed")
		if _, err := e.st.ApproveBatch(ctx, "apr_batch", now, []string{"apr_a"}, []string{"apr_b"},
			func(store.Request) ([]byte, string, error) {
				return []byte(`{"final":["` + payloadMarker + `"]}`), "final-sha", nil
			}, signFn(t, sg, now)); err != nil {
			t.Fatal(err)
		}
		check("batch approved, with the rewritten list")
		// The rewritten approved list is what the sealed row holds now.
		b, _ := e.st.GetRequest(ctx, "apr_batch")
		if h, err := e.st.Hydrate(ctx, b); err != nil || !bytes.Contains(h.Payload, []byte(`"final"`)) {
			t.Fatalf("the batch's sealed payload = %q, %v; want the approved list", h.Payload, err)
		}
		if _, err := e.st.Consume(ctx, "apr_a", "c", now); err != nil {
			t.Fatal(err)
		}
		check("consumed")
	})
}

func TestApproveBatchTooLargeForOneTransactionIsRefused(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		ctx := context.Background()
		now := e.clk.now()
		var dropped []string
		for i := range 25 {
			id := "apr_i" + strings.Repeat("x", i%3) + string(rune('a'+i))
			create(t, e, id, "k-"+id, "email-send")
			dropped = append(dropped, id)
		}
		keep := dropped[0]
		dropped = dropped[1:]
		create(t, e, "apr_batch", "kb", "email-send-batch")
		if _, err := confirmFrom(e, "apr_batch", "chal", now, nil); err != nil {
			t.Fatal(err)
		}
		_, err := e.st.ApproveBatch(ctx, "apr_batch", now, []string{keep}, dropped,
			func(store.Request) ([]byte, string, error) { return []byte(`{}`), "s", nil }, signFn(t, signer(t), now))
		if !errors.Is(err, store.ErrBatchTooLarge) {
			t.Fatalf("25 items with 24 dropped: err = %v, want ErrBatchTooLarge", err)
		}
		if r, _ := e.st.GetRequest(ctx, "apr_batch"); r.Status != store.StatusPending {
			t.Fatalf("a refused batch changed state to %s", r.Status)
		}
	})
}

func TestReaderAcceptsLegacyAndSealedRows(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		ctx := context.Background()
		now := e.clk.now()
		createMarked(t, e, "apr_old", "k-old", "email-send", now)
		legacyFrom(t, e, "apr_old")
		createMarked(t, e, "apr_new", "k-new", "email-send", now.Add(time.Second))

		for _, id := range []string{"apr_old", "apr_new"} {
			h, err := e.st.Hydrate(ctx, mustGet(t, e, id))
			if err != nil || !bytes.Contains(h.Payload, []byte(payloadMarker)) {
				t.Errorf("Hydrate(%s) = %q, %v; both shapes must read", id, h.Payload, err)
			}
		}
		// The legacy row is not in the owner queue, but the index still finds it.
		open, err := e.st.ListOpen(ctx, "pat")
		if err != nil || len(open) != 2 {
			t.Fatalf("ListOpen = %d rows, %v; want the legacy and the sealed request", len(open), err)
		}
		for _, r := range open {
			if len(r.Payload) != 0 {
				t.Errorf("ListOpen returned content for %s", r.ID)
			}
		}
		// Both decide the same way.
		if _, err := e.st.Approve(ctx, "apr_old", now, false, signFn(t, signer(t), now)); err != nil {
			t.Fatalf("approve a legacy row: %v", err)
		}
		if _, err := e.st.Deny(ctx, "apr_new", now); err != nil {
			t.Fatal(err)
		}
		if open, _ = e.st.ListOpen(ctx, "pat"); len(open) != 1 || open[0].ID != "apr_old" {
			t.Fatalf("ListOpen after deciding = %+v", open)
		}
	})
}

func TestMigrateRequestContentLeavesNoPlaintext(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		ctx := context.Background()
		now := e.clk.now()
		e.st.WithRetention(24*time.Hour, 0)
		createMarked(t, e, "apr_open", "k1", "email-send", now)
		createMarked(t, e, "apr_denied", "k2", "email-send", now)
		createMarked(t, e, "apr_stale", "k3", "email-send", now.Add(-48*time.Hour)) // past content_days
		for _, id := range []string{"apr_open", "apr_denied", "apr_stale"} {
			legacyFrom(t, e, id)
		}
		if _, err := e.st.Deny(ctx, "apr_denied", now); err != nil {
			t.Fatal(err)
		}
		// Deny rewrote the row through the current code, which leaves the old payload
		// in place until the migration runs; put the legacy shape back to be sure.
		legacyFrom(t, e, "apr_denied")

		leaks := 0
		_ = e.b.Scan(ctx, "REQ#", func(it estore.Item) error {
			if bytes.Contains(it.Data, []byte(payloadMarker)) {
				leaks++
			}
			return nil
		})
		if leaks != 3 {
			t.Fatalf("the setup holds %d legacy rows with the marker, want 3", leaks)
		}

		dry, err := e.st.MigrateRequestContent(ctx, true)
		if err != nil || dry.Legacy != 3 || dry.Sealed != 0 {
			t.Fatalf("dry run = %+v, %v; want 3 legacy and nothing written", dry, err)
		}
		if left, _ := e.st.CountLegacyContent(ctx); len(left) != 3 {
			t.Fatalf("a dry run changed rows: %v", left)
		}

		rep, err := e.st.MigrateRequestContent(ctx, false)
		if err != nil || rep.Legacy != 3 || rep.Sealed != 2 || rep.Dropped != 1 {
			t.Fatalf("migration = %+v, %v; want 3 legacy, 2 sealed, 1 dropped", rep, err)
		}
		assertNoMarker(t, e, "after the migration", payloadMarker, previewMarker)
		if left, _ := e.st.CountLegacyContent(ctx); len(left) != 0 {
			t.Fatalf("legacy rows remain: %v", left)
		}
		// The sealed ones kept their content, behind the seal; the stale one lost it.
		open := mustGet(t, e, "apr_open")
		if h, err := e.st.Hydrate(ctx, open); err != nil || !bytes.Contains(h.Payload, []byte(payloadMarker)) {
			t.Fatalf("migrated content = %q, %v", h.Payload, err)
		}
		if _, preview, err := e.st.HistoryContent(ctx, open); err != nil || !bytes.Contains(preview, []byte(previewMarker)) {
			t.Fatalf("the migrated preview = %q, %v", preview, err)
		}
		if _, err := e.st.Hydrate(ctx, mustGet(t, e, "apr_stale")); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("a request past content_days kept its content: %v", err)
		}
		// The open one is in the owner queue and the history now.
		if q, err := e.st.ListOwnerQueue(ctx, "pat"); err != nil || len(q) < 1 {
			t.Fatalf("owner queue after migration = %d, %v", len(q), err)
		}
		hist, _ := e.st.History(ctx, "pat")
		if len(hist) != 3 {
			t.Fatalf("history after migration has %d rows, want 3", len(hist))
		}
		for _, h := range hist {
			if h.ID == "apr_open" && h.Color != "#4269B1" {
				t.Errorf("the migrated metadata lost the account color: %+v", h)
			}
		}
	})
}

// A legacy row whose payload and preview together cannot fit one item keeps its
// payload sealed and drops the preview, so the plaintext still leaves the
// request row instead of the run failing on the item size limit.
func TestMigrateRequestContentTrimsOversizedPreview(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		ctx := context.Background()
		now := e.clk.now()
		r := mkReq("apr_big", "kbig", "email-send", now)
		r.Payload = json.RawMessage(`{"account_id":"acc_1","owner":"pat","recipients":["` + payloadMarker + `"]}`)
		big := `{"message":{"body":"` + strings.Repeat("x", store.MaxContentBytes+10_000) + `"}}`
		if _, _, err := e.st.CreateRequest(ctx, r, []byte(big)); err != nil {
			t.Fatal(err)
		}
		legacyFrom(t, e, "apr_big")
		rep, err := e.st.MigrateRequestContent(ctx, false)
		if err != nil || rep.Sealed != 1 || rep.Trimmed != 1 {
			t.Fatalf("migration = %+v, %v; want sealed with the preview trimmed", rep, err)
		}
		assertNoMarker(t, e, "after the migration", payloadMarker)
		row := mustGet(t, e, "apr_big")
		if h, err := e.st.Hydrate(ctx, row); err != nil || !bytes.Contains(h.Payload, []byte(payloadMarker)) {
			t.Fatalf("the payload must survive the trim: %q, %v", h.Payload, err)
		}
		if _, preview, err := e.st.HistoryContent(ctx, row); err != nil || len(preview) != 0 {
			t.Fatalf("the oversized preview was kept: %d bytes, %v", len(preview), err)
		}
		if left, _ := e.st.CountLegacyContent(ctx); len(left) != 0 {
			t.Fatalf("plaintext remains: %v", left)
		}
	})
}

func TestMigrateRequestContentIdempotent(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		ctx := context.Background()
		now := e.clk.now()
		createMarked(t, e, "apr_1", "k1", "email-send", now)
		createMarked(t, e, "apr_2", "k2", "email-send", now)
		legacyFrom(t, e, "apr_1")
		if rep, err := e.st.MigrateRequestContent(ctx, false); err != nil || rep.Sealed != 1 {
			t.Fatalf("first run = %+v, %v", rep, err)
		}
		snap := func() map[string]string {
			m := map[string]string{}
			for _, it := range rawRows(t, e) {
				m[it.PK+"|"+it.SK] = string(it.Data) + "|" + string(rune(it.Ver)) + "|" + it.TTL.String()
			}
			return m
		}
		before := snap()
		rep, err := e.st.MigrateRequestContent(ctx, false)
		if err != nil || rep.Legacy != 0 || rep.Sealed != 0 {
			t.Fatalf("second run = %+v, %v; want nothing to do", rep, err)
		}
		after := snap()
		if len(before) != len(after) {
			t.Fatalf("a second run changed the row count: %d -> %d", len(before), len(after))
		}
		for k, v := range before {
			if after[k] != v {
				t.Errorf("a second run rewrote %s", k)
			}
		}
	})
}

func TestMigrateRescanAfterDrainFailsOnLegacyContent(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		ctx := context.Background()
		now := e.clk.now()
		createMarked(t, e, "apr_1", "k1", "email-send", now)
		createMarked(t, e, "apr_straggler", "k2", "email-send", now)
		legacyFrom(t, e, "apr_1")

		var waited time.Duration
		// During the drain window an old instance, still serving a request it
		// started before Deploy 1 finished, writes a legacy row.
		straggle := func(_ context.Context, d time.Duration) error {
			waited = d
			legacyFrom(t, e, "apr_straggler")
			return nil
		}
		_, err := e.st.RunMigration(ctx, store.MigrateOptions{Drain: store.DrainWindow, Wait: straggle})
		if !errors.Is(err, store.ErrLegacyContentRemains) || !strings.Contains(err.Error(), "apr_straggler") {
			t.Fatalf("RunMigration = %v, want ErrLegacyContentRemains naming the straggler", err)
		}
		if waited != 30*time.Minute {
			t.Errorf("waited %v, want the 30 minute drain window", waited)
		}
		if waited <= store.ReceiptLifetime+store.ChallengeTTL {
			t.Errorf("the drain window %v must exceed the receipt and challenge lives", waited)
		}
		// Running it again seals the straggler and the re-scan comes back clean.
		if _, err := e.st.RunMigration(ctx, store.MigrateOptions{Drain: store.DrainWindow, Wait: func(context.Context, time.Duration) error { return nil }}); err != nil {
			t.Fatalf("second run: %v", err)
		}
		assertNoMarker(t, e, "after the second run", payloadMarker)
		// A dry run neither waits nor writes.
		legacyFrom(t, e, "apr_1")
		called := false
		if _, err := e.st.RunMigration(ctx, store.MigrateOptions{DryRun: true, Drain: store.DrainWindow, Wait: func(context.Context, time.Duration) error { called = true; return nil }}); err != nil || called {
			t.Fatalf("dry run waited=%v err=%v", called, err)
		}
	})
}

// spyBackend records the ops of every Transact.
type spyBackend struct {
	estore.Backend
	txs [][]estore.Op
}

func (s *spyBackend) Transact(ctx context.Context, ops []estore.Op) error {
	err := s.Backend.Transact(ctx, ops)
	if err == nil {
		s.txs = append(s.txs, append([]estore.Op(nil), ops...))
	}
	return err
}

func TestVersionBumpsInSameTransact(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		ctx := context.Background()
		spy := &spyBackend{Backend: e.b}
		st := store.NewWithClock(spy, sealer(t), e.clk.now)
		now := e.clk.now()
		sg := signer(t)
		version := func() int64 {
			v, err := st.Version(ctx, "pat")
			if err != nil {
				t.Fatal(err)
			}
			return v
		}
		mk := func(id string) {
			if _, ok, err := st.CreateRequest(ctx, mkReq(id, "k-"+id, "email-send", now), []byte(`{}`)); err != nil || !ok {
				t.Fatalf("create %s: %v %v", id, ok, err)
			}
		}
		step := func(name string, fn func()) {
			t.Helper()
			before, txs := version(), len(spy.txs)
			fn()
			if got := version(); got != before+1 {
				t.Errorf("%s: version %d -> %d, want exactly one bump", name, before, got)
			}
			if len(spy.txs) != txs+1 {
				t.Fatalf("%s: %d transactions, want one", name, len(spy.txs)-txs)
			}
			ops := spy.txs[len(spy.txs)-1]
			var incr, reqWrite int
			for _, op := range ops {
				switch {
				case op.Kind == estore.OpIncr && op.Item.PK == "VER#pat":
					incr++
				case op.Kind == estore.OpPut && op.Item.SK == "META" && strings.HasPrefix(op.Item.PK, "REQ#"):
					reqWrite++
				}
			}
			if incr != 1 || reqWrite != 1 {
				t.Errorf("%s: the Transact has %d version bumps and %d request writes, want 1 and 1", name, incr, reqWrite)
			}
		}
		step("create", func() { mk("apr_a") })
		step("confirm", func() {
			c := store.Challenge{Hash: "h1", Purpose: "approve", Owner: "pat", RequestID: "apr_a", PayloadSHA256: "sha-apr_a", Expires: now.Add(time.Minute)}
			if _, err := st.PutChallengeConfirmingFrom(ctx, c, now, func(store.Request) error { return nil }); err != nil {
				t.Fatal(err)
			}
		})
		step("approve", func() {
			if _, err := st.Approve(ctx, "apr_a", now, true, signFn(t, sg, now)); err != nil {
				t.Fatal(err)
			}
		})
		step("outcome", func() {
			if _, err := st.ApplyOutcome(ctx, "apr_a", store.OutcomeReport{State: store.OutcomeExecuting, Seq: 1}, now); err != nil {
				t.Fatal(err)
			}
		})
		mk("apr_b")
		step("deny", func() {
			if _, err := st.Deny(ctx, "apr_b", now); err != nil {
				t.Fatal(err)
			}
		})
		mk("apr_c")
		step("expiry", func() {
			if _, err := st.Fresh(ctx, "apr_c", now.Add(store.RequestLifetime)); err != nil {
				t.Fatal(err)
			}
		})
		// A write that does not happen does not bump: a repeat create and a repeat outcome.
		before := version()
		dup := mkReq("apr_dup", "k-apr_a", "email-send", now)
		dup.PayloadSHA256 = "sha-apr_a"
		if _, created, err := st.CreateRequest(ctx, dup, []byte(`{}`)); err != nil || created {
			t.Fatalf("idempotent re-create: created=%v err=%v", created, err)
		}
		if res, err := st.ApplyOutcome(ctx, "apr_a", store.OutcomeReport{State: store.OutcomeExecuting, Seq: 1}, now); err != nil || res.Applied {
			t.Fatalf("repeat outcome = %+v, %v", res, err)
		}
		if got := version(); got != before {
			t.Errorf("no-op writes moved the version %d -> %d", before, got)
		}
	})
}

// approved returns an approved request ready for outcome reports.
func approved(t *testing.T, e env, id string) {
	t.Helper()
	create(t, e, id, "k-"+id, "email-send")
	now := e.clk.now()
	if _, err := e.st.Approve(context.Background(), id, now, false, signFn(t, signer(t), now)); err != nil {
		t.Fatal(err)
	}
}

func report(t *testing.T, e env, id, state string, seq int64, reconcile bool) store.OutcomeResult {
	t.Helper()
	res, err := e.st.ApplyOutcome(context.Background(), id, store.OutcomeReport{State: state, Seq: seq, Reconcile: reconcile}, e.clk.now())
	if err != nil {
		t.Fatalf("outcome %s seq %d: %v", state, seq, err)
	}
	return res
}

func TestOutcomePushIdempotent(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		approved(t, e, "apr_1")
		first := report(t, e, "apr_1", store.OutcomeExecuting, 1, false)
		if !first.Applied || first.Ignored || first.Request.Outcome != store.OutcomeExecuting {
			t.Fatalf("first report = %+v", first)
		}
		v1, _ := e.st.Version(context.Background(), "pat")
		for range 3 {
			again := report(t, e, "apr_1", store.OutcomeExecuting, 1, false)
			if again.Applied || again.Ignored {
				t.Fatalf("a repeat of the stored report = %+v, want neither applied nor ignored", again)
			}
		}
		sent := report(t, e, "apr_1", store.OutcomeSent, 2, false)
		repeat := report(t, e, "apr_1", store.OutcomeSent, 2, false)
		if !sent.Applied || repeat.Applied || repeat.Ignored || repeat.Request.Outcome != store.OutcomeSent {
			t.Fatalf("sent then repeat = %+v / %+v", sent, repeat)
		}
		if v2, _ := e.st.Version(context.Background(), "pat"); v2 != v1+1 {
			t.Errorf("version %d -> %d: repeats must not bump, the one change must", v1, v2)
		}
	})
}

func TestOutcomeRejectsBackwardTransition(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		ctx := context.Background()
		now := e.clk.now()
		// Not an outcome at all: "authorized" is where a request starts, not a report.
		approved(t, e, "apr_1")
		for _, bad := range []string{"authorized", "pending", "approved", "", "sending"} {
			if _, err := e.st.ApplyOutcome(ctx, "apr_1", store.OutcomeReport{State: bad, Seq: 1}, now); !errors.Is(err, store.ErrInvalidTransition) {
				t.Errorf("outcome %q: err = %v, want ErrInvalidTransition", bad, err)
			}
		}
		// Expiry cannot follow execution.
		report(t, e, "apr_1", store.OutcomeExecuting, 1, false)
		if _, err := e.st.ApplyOutcome(ctx, "apr_1", store.OutcomeReport{State: store.OutcomeExpired, Seq: 2}, now); !errors.Is(err, store.ErrInvalidTransition) {
			t.Errorf("expired after executing: %v, want ErrInvalidTransition", err)
		}
		// A request that was never approved takes no outcome.
		create(t, e, "apr_pending", "kp", "email-send")
		if _, err := e.st.ApplyOutcome(ctx, "apr_pending", store.OutcomeReport{State: store.OutcomeFailed, Seq: 0}, now); !errors.Is(err, store.ErrInvalidTransition) {
			t.Errorf("outcome for a pending request: %v", err)
		}
		create(t, e, "apr_denied", "kd", "email-send")
		_, _ = e.st.Deny(ctx, "apr_denied", now)
		if _, err := e.st.ApplyOutcome(ctx, "apr_denied", store.OutcomeReport{State: store.OutcomeSent, Seq: 1}, now); !errors.Is(err, store.ErrInvalidTransition) {
			t.Errorf("outcome for a denied request: %v", err)
		}
		if _, err := e.st.ApplyOutcome(ctx, "apr_missing", store.OutcomeReport{State: store.OutcomeSent, Seq: 1}, now); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("outcome for an unknown request: %v", err)
		}
		// authorized -> failed and authorized -> expired are legal.
		approved(t, e, "apr_2")
		if r := report(t, e, "apr_2", store.OutcomeFailed, 0, false); !r.Applied {
			t.Errorf("authorized -> failed: %+v", r)
		}
		approved(t, e, "apr_3")
		if r := report(t, e, "apr_3", store.OutcomeExpired, 0, false); !r.Applied {
			t.Errorf("authorized -> expired: %+v", r)
		}
	})
}

func TestOutcomeTerminalPrecedence(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		// sent > uncertain > failed > expired: a lower late report is acknowledged
		// and not applied, a higher one replaces.
		approved(t, e, "apr_1")
		report(t, e, "apr_1", store.OutcomeExecuting, 1, false)
		report(t, e, "apr_1", store.OutcomeUncertain, 2, false)
		low := report(t, e, "apr_1", store.OutcomeFailed, 3, false)
		if low.Applied || !low.Ignored || low.Request.Outcome != store.OutcomeUncertain {
			t.Fatalf("failed after uncertain = %+v, want ignored", low)
		}
		if ex := report(t, e, "apr_1", store.OutcomeExecuting, 4, false); ex.Applied || !ex.Ignored || ex.Request.Outcome != store.OutcomeUncertain {
			t.Fatalf("executing after a terminal state = %+v, want ignored", ex)
		}
		high := report(t, e, "apr_1", store.OutcomeSent, 5, false)
		if !high.Applied || high.Request.Outcome != store.OutcomeSent {
			t.Fatalf("sent after uncertain = %+v, want applied", high)
		}
		for _, lower := range []string{store.OutcomeUncertain, store.OutcomeFailed, store.OutcomeExpired} {
			if r := report(t, e, "apr_1", lower, 6, false); r.Applied || !r.Ignored || r.Request.Outcome != store.OutcomeSent {
				t.Errorf("%s after sent = %+v, want ignored", lower, r)
			}
		}

		approved(t, e, "apr_2")
		report(t, e, "apr_2", store.OutcomeExpired, 0, false)
		if r := report(t, e, "apr_2", store.OutcomeFailed, 0, false); !r.Applied {
			t.Errorf("failed replaces expired: %+v", r)
		}
		if r := report(t, e, "apr_2", store.OutcomeExpired, 0, false); r.Applied || !r.Ignored {
			t.Errorf("expired after failed: %+v", r)
		}

		// uncertain -> failed is an operator reconcile, and only with the flag.
		approved(t, e, "apr_3")
		report(t, e, "apr_3", store.OutcomeUncertain, 1, false)
		if r := report(t, e, "apr_3", store.OutcomeFailed, 2, false); r.Applied {
			t.Errorf("uncertain -> failed without reconcile applied: %+v", r)
		}
		if r := report(t, e, "apr_3", store.OutcomeFailed, 3, true); !r.Applied || r.Request.Outcome != store.OutcomeFailed {
			t.Errorf("reconciled uncertain -> failed = %+v", r)
		}
		approved(t, e, "apr_4")
		report(t, e, "apr_4", store.OutcomeUncertain, 1, false)
		if r := report(t, e, "apr_4", store.OutcomeSent, 2, false); !r.Applied {
			t.Errorf("uncertain -> sent = %+v", r)
		}
	})
}

func TestSweepRecordsALapsedApprovalAsExpired(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		ctx := context.Background()
		approved(t, e, "apr_1")
		approved(t, e, "apr_2")
		report(t, e, "apr_2", store.OutcomeExecuting, 1, false) // a claim is under way
		if _, err := e.st.Consume(ctx, "apr_2", "c", e.clk.now()); err != nil {
			t.Fatal(err)
		}
		e.clk.add(store.ReceiptLifetime + time.Second)
		if _, err := e.st.Sweep(ctx, "pat", e.clk.now()); err != nil {
			t.Fatal(err)
		}
		if r := mustGet(t, e, "apr_1"); r.Outcome != store.OutcomeExpired || r.OutcomeReason != "receipt_lapsed" {
			t.Errorf("a lapsed, unconsumed approval has outcome %q (%s), want expired", r.Outcome, r.OutcomeReason)
		}
		if r := mustGet(t, e, "apr_2"); r.Outcome != store.OutcomeExecuting {
			t.Errorf("a consumed approval's outcome was overwritten: %q", r.Outcome)
		}
		// A sweep again changes nothing, and a late sent still outranks expired.
		v, _ := e.st.Version(ctx, "pat")
		if _, err := e.st.Sweep(ctx, "pat", e.clk.now()); err != nil {
			t.Fatal(err)
		}
		if v2, _ := e.st.Version(ctx, "pat"); v2 != v {
			t.Errorf("a repeat sweep bumped the version %d -> %d", v, v2)
		}
		if r := report(t, e, "apr_1", store.OutcomeSent, 1, false); !r.Applied {
			t.Errorf("sent after expired: %+v", r)
		}
	})
}

func TestOutcomeOlderSeqIgnored(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		approved(t, e, "apr_1")
		report(t, e, "apr_1", store.OutcomeExecuting, 5, false)
		// A late executing report with an older sequence, and a higher-precedence
		// report with an older sequence, are both ignored: the sequence decides first.
		for _, st := range []string{store.OutcomeExecuting, store.OutcomeSent, store.OutcomeFailed} {
			r := report(t, e, "apr_1", st, 4, false)
			if r.Applied || !r.Ignored || r.Request.Outcome != store.OutcomeExecuting || r.Request.OutcomeSeq != 5 {
				t.Errorf("%s at seq 4 behind seq 5 = %+v, want ignored", st, r)
			}
		}
		if r := report(t, e, "apr_1", store.OutcomeSent, 6, false); !r.Applied || r.Request.OutcomeSeq != 6 {
			t.Errorf("a newer sequence applies: %+v", r)
		}
	})
}

func trustReport(t *testing.T, e env, id string, seq int64, trust []estore.TrustResult) store.OutcomeResult {
	t.Helper()
	res, err := e.st.ApplyOutcome(context.Background(), id, store.OutcomeReport{State: store.OutcomeSent, Seq: seq, Reason: "sent", Trust: trust}, e.clk.now())
	if err != nil {
		t.Fatalf("sent with trust seq %d: %v", seq, err)
	}
	return res
}

var someTrust = []estore.TrustResult{
	{AddressSHA256: estore.AddressSHA256("a@x.org"), Result: estore.TrustResultTrusted},
	{AddressSHA256: estore.AddressSHA256("b@x.org"), Result: estore.TrustResultKeptBlocked},
	{AddressSHA256: estore.AddressSHA256("c@x.org"), Result: estore.TrustResultFailed},
}

func historyTrust(t *testing.T, e env, id string) []estore.TrustResult {
	t.Helper()
	hist, err := e.st.History(context.Background(), "pat")
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range hist {
		if h.ID == id {
			return h.TrustResults
		}
	}
	t.Fatalf("no history entry for %s", id)
	return nil
}

func TestOutcomeTrustResultsAfterSentAreStoredNotDroppedAsARepeat(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		approved(t, e, "apr_1")
		report(t, e, "apr_1", store.OutcomeExecuting, 1, false)
		report(t, e, "apr_1", store.OutcomeSent, 2, false)
		r := trustReport(t, e, "apr_1", 3, someTrust)
		if !r.Applied || r.Request.Outcome != store.OutcomeSent || r.Request.OutcomeSeq != 3 {
			t.Fatalf("sent with results after sent = %+v, want applied", r)
		}
		got, err := e.st.GetRequest(context.Background(), "apr_1")
		if err != nil || len(got.TrustResults) != 3 || got.TrustResults[1] != someTrust[1] {
			t.Fatalf("request = %+v, %v", got.TrustResults, err)
		}
		if h := historyTrust(t, e, "apr_1"); len(h) != 3 || h[2] != someTrust[2] {
			t.Fatalf("history results = %+v", h)
		}
		if again := trustReport(t, e, "apr_1", 3, someTrust); again.Applied || again.Ignored {
			t.Errorf("a retried results report = %+v, want a quiet repeat", again)
		}
	})
}

// The sweeper can push the results row before the plain sent row. The later
// sequence wins and the stale sent report must not clear the results.
func TestOutcomeTrustResultsSurviveAStaleSentReport(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		approved(t, e, "apr_1")
		report(t, e, "apr_1", store.OutcomeExecuting, 1, false)
		if r := trustReport(t, e, "apr_1", 3, someTrust); !r.Applied || r.Request.Outcome != store.OutcomeSent {
			t.Fatalf("results first = %+v", r)
		}
		if r := report(t, e, "apr_1", store.OutcomeSent, 2, false); r.Applied || !r.Ignored {
			t.Fatalf("stale sent = %+v, want ignored", r)
		}
		if h := historyTrust(t, e, "apr_1"); len(h) != 3 {
			t.Fatalf("history results after a stale report = %+v", h)
		}
	})
}

func TestOutcomeWithoutTrustLeavesResultsEmpty(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		approved(t, e, "apr_1")
		report(t, e, "apr_1", store.OutcomeSent, 2, false)
		if h := historyTrust(t, e, "apr_1"); len(h) != 0 {
			t.Fatalf("results = %+v, want none", h)
		}
	})
}

// The two kinds the email sweeper applies without the agent (#131): when one
// lapses unapplied, History reads expired, never approved.
func TestSweepRecordsALapsedSweptKindAsExpired(t *testing.T) {
	for _, kind := range []string{"account-invite-enable", "contact-trust-batch"} {
		t.Run(kind, func(t *testing.T) {
			backends(t, func(t *testing.T, e env) {
				ctx := context.Background()
				create(t, e, "apr_1", "k-apr_1", kind)
				now := e.clk.now()
				if _, err := e.st.Approve(ctx, "apr_1", now, false, signFn(t, signer(t), now)); err != nil {
					t.Fatal(err)
				}
				e.clk.add(store.ReceiptLifetime + time.Second)
				if _, err := e.st.Sweep(ctx, "pat", e.clk.now()); err != nil {
					t.Fatal(err)
				}
				if r := mustGet(t, e, "apr_1"); r.Outcome != store.OutcomeExpired || r.OutcomeReason != "receipt_lapsed" {
					t.Errorf("outcome %q (%s), want expired (receipt_lapsed)", r.Outcome, r.OutcomeReason)
				}
			})
		})
	}
}

// A dry run is a terminal outcome that replaces an early failed report and is
// never replaced by a lower one.
func TestOutcomeWouldSendRanksAboveFailed(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		approved(t, e, "apr_dry")
		if r := report(t, e, "apr_dry", store.OutcomeFailed, 0, false); !r.Applied {
			t.Fatalf("early failed = %+v", r)
		}
		if r := report(t, e, "apr_dry", store.OutcomeWouldSend, 1, false); !r.Applied || r.Request.Outcome != store.OutcomeWouldSend {
			t.Fatalf("would_send = %+v", r)
		}
		if r := report(t, e, "apr_dry", store.OutcomeFailed, 2, false); !r.Ignored {
			t.Fatalf("failed after would_send = %+v, want ignored", r)
		}
	})
}

// A refusal reported before the claim (sequence 0) is not final: the retry's
// own reports, executing included, replace it.
func TestOutcomeEarlyRefusalIsReplacedByTheRetry(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		approved(t, e, "apr_retry")
		report(t, e, "apr_retry", store.OutcomeFailed, 0, false)
		if r := report(t, e, "apr_retry", store.OutcomeExecuting, 1, false); !r.Applied || r.Request.Outcome != store.OutcomeExecuting {
			t.Fatalf("executing after an early refusal = %+v", r)
		}
		if r := report(t, e, "apr_retry", store.OutcomeSent, 2, false); !r.Applied {
			t.Fatalf("sent = %+v", r)
		}
	})
}

// A claimed send that fails without an executing report (the mailbox could not
// be opened after the approval was consumed) reports failed at a positive
// sequence. It replaces the early refusal even though the states look equal,
// while a genuine repeat stays a no-op.
func TestOutcomeClaimedFailureReplacesEarlyRefusal(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		approved(t, e, "apr_cf")
		ctx := context.Background()
		if _, err := e.st.ApplyOutcome(ctx, "apr_cf", store.OutcomeReport{State: store.OutcomeFailed, Seq: 0, Reason: "rate_limited"}, e.clk.now()); err != nil {
			t.Fatal(err)
		}
		r, err := e.st.ApplyOutcome(ctx, "apr_cf", store.OutcomeReport{State: store.OutcomeFailed, Seq: 1, Reason: "failed"}, e.clk.now())
		if err != nil || !r.Applied || r.Request.OutcomeSeq != 1 || r.Request.OutcomeReason != "failed" {
			t.Fatalf("claimed failure = %+v, %v", r, err)
		}
		if again := report(t, e, "apr_cf", store.OutcomeFailed, 1, false); again.Applied || again.Ignored {
			t.Fatalf("repeat = %+v, want a plain no-op", again)
		}
	})
}

type rep struct {
	state, reason string
	seq           int64
	reconcile     bool
	trust         bool
}

func permutations(n int) [][]int {
	if n == 1 {
		return [][]int{{0}}
	}
	var out [][]int
	for _, p := range permutations(n - 1) {
		for i := 0; i <= len(p); i++ {
			q := append(append(append([]int{}, p[:i]...), n-1), p[i:]...)
			out = append(out, q)
		}
	}
	return out
}

// Where reports can arrive in any order (the outbox retries and the sweeper
// races the inline push), the stored outcome must not depend on the order.
func TestOutcomeFinalStateIsOrderIndependent(t *testing.T) {
	trust := []estore.TrustResult{{AddressSHA256: estore.AddressSHA256("a@example.com"), Result: "trusted"}}
	for _, c := range []struct {
		name      string
		reports   []rep
		want      string
		wantSeq   int64
		wantTrust bool
		wantWhy   string
	}{
		{"refused then retried and sent", []rep{{state: store.OutcomeFailed, reason: "rate_limited"}, {state: store.OutcomeExecuting, seq: 1}, {state: store.OutcomeSent, seq: 2}}, store.OutcomeSent, 2, false, ""},
		{"refused then claimed failure", []rep{{state: store.OutcomeFailed, reason: "blocked"}, {state: store.OutcomeFailed, reason: "failed", seq: 1}}, store.OutcomeFailed, 1, false, "failed"},
		{"refused then retried and uncertain", []rep{{state: store.OutcomeFailed, reason: "blocked"}, {state: store.OutcomeExecuting, seq: 1}, {state: store.OutcomeUncertain, seq: 2}}, store.OutcomeUncertain, 2, false, ""},
		{"sent then trust results", []rep{{state: store.OutcomeExecuting, seq: 1}, {state: store.OutcomeSent, seq: 2}, {state: store.OutcomeSent, seq: 3, trust: true}}, store.OutcomeSent, 3, true, ""},
		{"two early refusals, one terminal", []rep{{state: store.OutcomeFailed, reason: "receipt_invalid"}, {state: store.OutcomeFailed, reason: "rate_limited"}}, store.OutcomeFailed, 0, false, "receipt_invalid"},
		{"dry run after a refusal", []rep{{state: store.OutcomeFailed, reason: "blocked"}, {state: store.OutcomeWouldSend, seq: 1}}, store.OutcomeWouldSend, 1, false, ""},
		{"uncertain then operator reconcile", []rep{{state: store.OutcomeExecuting, seq: 1}, {state: store.OutcomeUncertain, seq: 2}, {state: store.OutcomeFailed, seq: 3, reconcile: true}}, store.OutcomeFailed, 3, false, ""},
		{"uncertain then the sent copy turns up", []rep{{state: store.OutcomeExecuting, seq: 1}, {state: store.OutcomeUncertain, seq: 2}, {state: store.OutcomeSent, seq: 3}}, store.OutcomeSent, 3, false, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			for pi, perm := range permutations(len(c.reports)) {
				backends(t, func(t *testing.T, e env) {
					id := fmt.Sprintf("apr_p%d", pi)
					approved(t, e, id)
					for _, i := range perm {
						r := c.reports[i]
						or := store.OutcomeReport{State: r.state, Seq: r.seq, Reason: r.reason, Reconcile: r.reconcile}
						if r.trust {
							or.Trust = trust
						}
						if _, err := e.st.ApplyOutcome(context.Background(), id, or, e.clk.now()); err != nil {
							t.Fatalf("order %v: %v", perm, err)
						}
					}
					got, err := e.st.GetRequest(context.Background(), id)
					if err != nil {
						t.Fatal(err)
					}
					if got.Outcome != c.want || got.OutcomeSeq != c.wantSeq || (len(got.TrustResults) > 0) != c.wantTrust || (c.wantWhy != "" && got.OutcomeReason != c.wantWhy) {
						t.Errorf("order %v: outcome %s seq %d trust %d reason %q; want %s seq %d trust %v reason %q", perm, got.Outcome, got.OutcomeSeq, len(got.TrustResults), got.OutcomeReason, c.want, c.wantSeq, c.wantTrust, c.wantWhy)
					}
				})
			}
		})
	}
}

// beforeTransact runs hook once, just before the first Transact reaches the
// backend, so a test can place a second caller between a method's read and
// its conditional write without relying on goroutine scheduling.
type beforeTransact struct {
	estore.Backend
	once sync.Once
	hook func()
}

func (b *beforeTransact) Transact(ctx context.Context, ops []estore.Op) error {
	b.once.Do(b.hook)
	return b.Backend.Transact(ctx, ops)
}

// A redemption that lost the race between reading the token and consuming it
// reports not found, whichever caller got there first.
func TestRedeemEnrollTokenLosingTheRaceIsNotFound(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		ctx := context.Background()
		now := e.clk.now()
		tok := store.NewToken()
		if err := e.st.CreateEnrollToken(ctx, store.EnrollToken{Hash: store.Hash(tok), Owner: "pat", Expires: now.Add(store.EnrollTTL)}); err != nil {
			t.Fatal(err)
		}
		hook := &beforeTransact{Backend: e.b}
		hook.hook = func() {
			winner := store.Credential{Owner: "pat", ID: "winner", Data: json.RawMessage(`{}`), Created: now}
			if err := e.st.RedeemEnrollToken(ctx, store.Hash(tok), now, winner); err != nil {
				t.Errorf("the winning redemption: %v", err)
			}
		}
		loser := store.NewWithClock(hook, sealer(t), e.clk.now)
		err := loser.RedeemEnrollToken(ctx, store.Hash(tok), now, store.Credential{Owner: "pat", ID: "loser", Data: json.RawMessage(`{}`), Created: now})
		if !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("the losing redemption: %v, want ErrNotFound", err)
		}
		if creds, _ := e.st.ListCredentials(ctx, "pat"); len(creds) != 1 || creds[0].ID != "winner" {
			t.Fatalf("credentials = %+v, want only the winner", creds)
		}
	})
}

// A take that lost the race between reading the challenge and deleting it
// reports not found, as a replay does.
func TestTakeChallengeLosingTheRaceIsNotFound(t *testing.T) {
	backends(t, func(t *testing.T, e env) {
		ctx := context.Background()
		c := store.Challenge{Hash: store.Hash("chal"), Purpose: "approve", Owner: "pat", RequestID: "apr_1", PayloadSHA256: "p", Session: json.RawMessage(`{}`), Expires: e.clk.now().Add(store.ChallengeTTL)}
		if err := e.st.PutChallenge(ctx, c); err != nil {
			t.Fatal(err)
		}
		hook := &beforeTransact{Backend: e.b}
		hook.hook = func() {
			if got, err := e.st.TakeChallenge(ctx, c.Hash, e.clk.now()); err != nil || got.RequestID != "apr_1" {
				t.Errorf("the winning take: %+v, %v", got, err)
			}
		}
		loser := store.NewWithClock(hook, sealer(t), e.clk.now)
		if _, err := loser.TakeChallenge(ctx, c.Hash, e.clk.now()); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("the losing take: %v, want ErrNotFound", err)
		}
	})
}
