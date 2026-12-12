package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/accounts/envelope"
	estore "github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/accounts/store/sqlite"
	"github.com/change-fabric/moose/internal/approver/store"
)

func TestRunReportsAndFailsOnLegacyContentAfterTheDrain(t *testing.T) {
	ctx := context.Background()
	b, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	seal, _ := envelope.NewLocal(key)
	now := time.Now().UTC().Truncate(time.Second)
	st := store.NewWithClock(b, seal, func() time.Time { return now })
	legacy := func(id string) {
		r := store.Request{
			ID: id, Owner: "owner", Kind: "email-send", IdempotencyKey: "k-" + id, PayloadSHA256: "sha-" + id,
			Created: now, Expires: now.Add(store.RequestLifetime), Status: store.StatusPending,
			Payload: json.RawMessage(`{"recipients":["legacy@secret.example"]}`),
		}
		raw, _ := json.Marshal(r)
		if err := b.Transact(ctx, []estore.Op{{Kind: estore.OpPut, Item: estore.Item{PK: "REQ#" + id, SK: "META", G1: "OPEN#pat", Data: raw, TTL: now.Add(store.RequestKeep)}}}); err != nil {
			t.Fatal(err)
		}
	}
	legacy("apr_1")

	var out bytes.Buffer
	if err := run(ctx, st, true, store.DrainWindow, nil, &out); err != nil || !strings.Contains(out.String(), "dry run, nothing written") || !strings.Contains(out.String(), "1 held unsealed content") {
		t.Fatalf("dry run: %v\n%s", err, out.String())
	}
	out.Reset()
	if err := run(ctx, st, false, store.DrainWindow, func(context.Context, time.Duration) error { return nil }, &out); err != nil {
		t.Fatalf("run: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "sealed 1") || !strings.Contains(out.String(), "found no legacy content") {
		t.Errorf("output:\n%s", out.String())
	}
	if left, _ := st.CountLegacyContent(ctx); len(left) != 0 {
		t.Fatalf("legacy rows remain: %v", left)
	}

	// An old instance writes during the drain window: the run fails, naming it.
	legacy("apr_2")
	out.Reset()
	err = run(ctx, st, false, store.DrainWindow, func(context.Context, time.Duration) error { legacy("apr_3"); return nil }, &out)
	if !errors.Is(err, store.ErrLegacyContentRemains) || !strings.Contains(err.Error(), "apr_3") {
		t.Fatalf("run = %v, want ErrLegacyContentRemains naming apr_3", err)
	}
}
