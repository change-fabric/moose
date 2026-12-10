package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/accounts/store/sqlite"
	"github.com/change-fabric/moose/internal/approver/api"
	"github.com/change-fabric/moose/internal/email/outbox"
)

// keysFile is the file the sweeper's IAM policy (deploy/terraform/email,
// attachments.tf) builds its dynamodb:LeadingKeys conditions from.
const keysFile = "../../deploy/terraform/email/sweeper-dynamo-keys.json"

type sweeperKeys struct {
	Table map[string][]string `json:"table"`
	Index map[string][]string `json:"index"`
}

// recorder notes the IAM action and the partition key each backend call
// needs: pk for a table call (every item of a transaction on its own), g1 for
// a Query of the index.
type recorder struct {
	store.Backend
	got sweeperKeys
}

func (r *recorder) add(m map[string][]string, action, key string) {
	m[action] = append(m[action], key)
}

func (r *recorder) Get(ctx context.Context, pk, sk string) (store.Item, bool, error) {
	r.add(r.got.Table, "dynamodb:GetItem", pk)
	return r.Backend.Get(ctx, pk, sk)
}

func (r *recorder) Query(ctx context.Context, pk, skPrefix string) ([]store.Item, error) {
	r.add(r.got.Table, "dynamodb:Query", pk)
	return r.Backend.Query(ctx, pk, skPrefix)
}

func (r *recorder) QueryIndex(ctx context.Context, g1 string) ([]store.Item, error) {
	r.add(r.got.Index, "dynamodb:Query", g1)
	return r.Backend.QueryIndex(ctx, g1)
}

func (r *recorder) Scan(ctx context.Context, pkPrefix string, fn func(store.Item) error) error {
	r.add(r.got.Table, "dynamodb:Scan", pkPrefix)
	return r.Backend.Scan(ctx, pkPrefix, fn)
}

func (r *recorder) Transact(ctx context.Context, ops []store.Op) error {
	for _, op := range ops {
		action := map[store.OpKind]string{store.OpPut: "dynamodb:PutItem", store.OpDelete: "dynamodb:DeleteItem", store.OpIncr: "dynamodb:UpdateItem"}[op.Kind]
		r.add(r.got.Table, action, op.Item.PK)
	}
	return r.Backend.Transact(ctx, ops)
}

// like is IAM StringLike for the patterns the file uses: a trailing * or none.
func like(pattern, key string) bool {
	if p, ok := strings.CutSuffix(pattern, "*"); ok {
		return strings.HasPrefix(key, p)
	}
	return pattern == key
}

// compare fails on a key no pattern of its action allows (prod would deny
// it) and on a pattern no key used (the grant is wider than the code).
func compare(t *testing.T, where string, policy, got map[string][]string) {
	t.Helper()
	for action, keys := range got {
		for _, k := range keys {
			allowed := false
			for _, p := range policy[action] {
				allowed = allowed || like(p, k)
			}
			if !allowed {
				t.Errorf("%s: the sweeper calls %s on %q, which %s does not allow", where, action, k, keysFile)
			}
		}
	}
	for action, patterns := range policy {
		for _, p := range patterns {
			used := false
			for _, k := range got[action] {
				used = used || like(p, k)
			}
			if !used {
				t.Errorf("%s: %s grants %s on %q, which the sweeper never uses", where, keysFile, action, p)
			}
		}
	}
}

// The Lambda's send and outbox steps use exactly the row families the IAM
// policy grants them, action by action. The run covers post-send recovery
// (a new trusted contact, a blocked one kept, a known mark, a contact batch a
// stalled call already claimed), abandoned post-send work, and outbox rows
// both retried and pushed.
func TestSweeperIAMMatchesTheKeysItUses(t *testing.T) {
	raw, err := os.ReadFile(keysFile)
	if err != nil {
		t.Fatal(err)
	}
	var policy sweeperKeys
	if err := json.Unmarshal(raw, &policy); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	b, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "e.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	seed := store.New(b)
	at := time.Now().UTC()
	sent := at.Add(-time.Hour)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(seed.CreateAccount(ctx, store.Account{Owner: "pat", ID: "acc_1", Provider: store.ProviderGoogle, ProviderUID: "me@x.org",
		Address: "me@x.org", Nickname: "me", Status: store.StatusOK, Created: at, Updated: at}))
	must(seed.PutContact(ctx, store.Contact{AccountID: "acc_1", Address: "blocked@y.org", Trust: store.TrustBlocked, Updated: at}))
	payload, err := json.Marshal(api.EmailSendPayload{Owner: "pat", AccountID: "acc_1", FromAddress: "me@x.org",
		Recipients:   []string{"new@y.org", "blocked@y.org", "known@y.org"},
		TrustChanges: []api.TrustChange{{Address: "new@y.org", To: store.TrustTrusted}, {Address: "blocked@y.org", To: store.TrustTrusted}}})
	must(err)
	for _, id := range []string{"apr_ok", "apr_claimed", "apr_gone"} {
		if id != "apr_gone" {
			_, _, err := seed.CreateApproval(ctx, store.Approval{ID: id, Owner: "pat", Kind: store.KindEmailSend, AccountID: "acc_1",
				IdempotencyKey: "idem_" + id, Payload: payload, Status: store.ApprovalConsumed}, sent)
			must(err)
		}
		must(seed.ClaimSend(ctx, store.SendRow{RequestID: id, Owner: "pat", AccountID: "acc_1", Created: sent}, 9))
		_, err := seed.AdvanceSend(ctx, id, store.SendClaimed, store.SendSent, "m_"+id, sent)
		must(err)
	}
	// A stalled original call already claimed this request's contact batch.
	_, err = seed.ApplyContactBatch(ctx, store.ContactBatchRow{RequestID: "apr_claimed", Owner: "pat", AccountID: "acc_1", Created: sent}, []string{"new@y.org"})
	must(err)

	rec := &recorder{Backend: b, got: sweeperKeys{Table: map[string][]string{}, Index: map[string][]string{}}}
	st := store.New(rec)
	rep, err := newSendSweeper(st, quiet()).SweepSends(ctx)
	if err != nil || rep.Recovered != 2 || rep.Abandoned != 1 {
		t.Fatalf("send step = %+v %v, want two recovered and one abandoned", rep, err)
	}
	clk := at
	ap := &flakyApprover{down: true}
	run := &outbox.Runner{Store: st, Push: ap, Now: func() time.Time { return clk }, Log: quiet()}
	must(runOutbox(ctx, quiet(), run)) // the approver is down: rows are rewritten
	clk, ap.down = clk.Add(24*time.Hour), false
	must(runOutbox(ctx, quiet(), run)) // it is back: rows are pushed and deleted
	if rows, _ := seed.ListOutbox(ctx); len(rows) != 0 || len(ap.got) == 0 {
		t.Fatalf("outbox after the retry = %d rows, %d pushed, want all pushed", len(rows), len(ap.got))
	}

	compare(t, "table", policy.Table, rec.got.Table)
	compare(t, "index", policy.Index, rec.got.Index)
	if t.Failed() {
		for _, m := range []map[string][]string{rec.got.Table, rec.got.Index} {
			for action, keys := range m {
				sort.Strings(keys)
				t.Logf("used %s: %v", action, keys)
			}
		}
	}
}
