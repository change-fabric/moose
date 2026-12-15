package main

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/config"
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

// TestProtonConnectEndpointsFromConfig: the Proton connect form reaches the
// endpoints in config, defaults security to starttls, and a flag-on deployment
// with no usable endpoints fails to start.
func TestProtonConnectEndpointsFromConfig(t *testing.T) {
	cfg := devConfig(t)
	cfg.Email.Proton = config.EmailProton{Enabled: true, IMAPHost: "gw.tailnet.example", IMAPPort: "1143", SMTPHost: "gw.tailnet.example", SMTPPort: "1025"}
	w, err := buildConnect(context.Background(), cfg, quiet, noAWS)
	if err != nil {
		t.Fatal(err)
	}
	defer w.store.Close()
	d, err := protonConnectDeps(cfg.Email.Proton, nil)
	if err != nil || d.IMAPHost != "gw.tailnet.example" || d.IMAPPort != 1143 || d.SMTPPort != 1025 || d.IMAPSecurity != "starttls" || d.SMTPSecurity != "starttls" {
		t.Fatalf("deps = %+v, %v", d, err)
	}

	cfg = devConfig(t)
	cfg.Email.Proton = config.EmailProton{Enabled: true, IMAPHost: "gw.tailnet.example", SMTPHost: "gw.tailnet.example"}
	if _, err := buildConnect(context.Background(), cfg, quiet, noAWS); err == nil {
		t.Fatal("proton enabled without ports started")
	}

	cfg = devConfig(t)
	cfg.Email.Proton = config.EmailProton{IMAPHost: "x"}
	if w, err := buildConnect(context.Background(), cfg, quiet, noAWS); err != nil {
		t.Fatalf("flag off with partial endpoints: %v", err)
	} else {
		w.store.Close()
	}
}
