package main

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/accounts/store"
)

// TestProtonKillSwitchScope: the kill-switch CLI accepts provider=proton and
// sets only the proton switch.
func TestProtonKillSwitchScope(t *testing.T) {
	w, err := buildConnect(context.Background(), devConfig(t), quiet, noAWS)
	if err != nil {
		t.Fatal(err)
	}
	defer w.store.Close()
	ctx := context.Background()
	var out bytes.Buffer
	if err := killSwitch(ctx, w.store, []string{"on", "provider=proton", "bridge", "drill"}, &out, time.Now()); err != nil {
		t.Fatal(err)
	}
	if ks, _ := w.store.ProviderKillSwitch(ctx, store.ProviderProton); !ks.On || ks.Reason != "bridge drill" {
		t.Fatalf("proton switch = %+v", ks)
	}
	if ks, _ := w.store.ProviderKillSwitch(ctx, store.ProviderGoogle); ks.On {
		t.Fatal("the proton switch set google's")
	}
}

// TestEnabledProvidersFollowsProtonFlag: proton accounts are usable only while
// email.proton.enabled is on.
func TestEnabledProvidersFollowsProtonFlag(t *testing.T) {
	cfg := devConfig(t)
	if enabledProviders(*cfg.Email)(store.ProviderProton) {
		t.Fatal("proton is enabled with the flag off")
	}
	cfg.Email.Proton.Enabled = true
	if !enabledProviders(*cfg.Email)(store.ProviderProton) {
		t.Fatal("proton is disabled with the flag on")
	}
}
