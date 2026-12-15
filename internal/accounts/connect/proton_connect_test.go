package connect_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/change-fabric/moose/internal/accounts/connect"
	"github.com/change-fabric/moose/internal/accounts/envelope"
	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/email/smtpimap"
	"github.com/change-fabric/moose/internal/email/smtpimap/smtpimaptest"
)

const bridgePW = "bridge-pw-1234"

type protonRig struct {
	*rig
	mail *smtpimaptest.Server
	mu   sync.Mutex
	seen []string
}

// newProtonRig is the connect server with email.proton.enabled on, in front of
// a fake Bridge gateway: a self-signed STARTTLS IMAP and SMTP server that only a
// pinned connection reaches. Every address the dialer is asked for is recorded.
func newProtonRig(t *testing.T) *protonRig {
	t.Helper()
	srv, err := smtpimaptest.NewWithOptions(map[string]string{aliceAddr: bridgePW}, smtpimaptest.Options{IMAPStartTLS: true, SelfSigned: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	pr := &protonRig{mail: srv}
	pr.rig = newRigWith(t, true, func(d *connect.Deps) {
		d.Proton = true
		d.ProtonConnect = &connect.ProtonDeps{
			IMAPHost: smtpimaptest.Host, IMAPPort: srv.IMAPPort, IMAPSecurity: smtpimap.SecuritySTARTTLS,
			SMTPHost: smtpimaptest.Host, SMTPPort: srv.SMTPPort, SMTPSecurity: smtpimap.SecuritySTARTTLS,
			Dialer: func(ctx context.Context, network, addr string) (net.Conn, error) {
				pr.mu.Lock()
				pr.seen = append(pr.seen, addr)
				pr.mu.Unlock()
				return smtpimaptest.Dial(ctx, network, addr)
			},
		}
	})
	return pr
}

func (r *protonRig) dialed() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.seen...)
}

func (r *protonRig) form(password, pin string) url.Values {
	f := url.Values{"username": {aliceAddr}, "password": {password}}
	if pin != "" {
		f.Set("pin", pin)
	}
	return f
}

func (r *protonRig) stored() []store.Account {
	var out []store.Account
	for _, a := range r.accounts() {
		if a.Provider == store.ProviderProton {
			out = append(out, a)
		}
	}
	return out
}

// TestProtonPinConfirmRequired: a submit without a confirmed pin only probes. It
// answers the certificate fingerprint, logs in to nothing and stores nothing.
// Only the same submit carrying that fingerprint verifies, pinned, and seals.
func TestProtonPinConfirmRequired(t *testing.T) {
	r := newProtonRig(t)
	res, body := r.post(connect.ProtonPath, r.form(bridgePW, ""))
	r.wantStatus(res, http.StatusOK)
	var probe struct{ Fingerprint string }
	if err := json.Unmarshal([]byte(body), &probe); err != nil || probe.Fingerprint != r.mail.Fingerprint {
		t.Fatalf("probe answer = %s (%v), want the server's fingerprint", body, err)
	}
	if len(r.stored()) != 0 {
		t.Fatal("the probe stored an account")
	}
	if want := []string{net.JoinHostPort(smtpimaptest.Host, strconv.Itoa(r.mail.IMAPPort))}; strings.Join(r.dialed(), ",") != strings.Join(want, ",") {
		t.Errorf("the probe dialed %v, want only the IMAP endpoint (no login, no SMTP)", r.dialed())
	}
	if strings.Contains(body, bridgePW) {
		t.Error("the probe answer echoes the password")
	}

	// A different fingerprint is the owner confirming a certificate the server
	// does not present: refused, nothing stored.
	wrong := strings.Repeat("ab", 32)
	res, body = r.post(connect.ProtonPath, r.form(bridgePW, wrong))
	r.wantStatus(res, http.StatusConflict)
	if len(r.stored()) != 0 || strings.Contains(body, bridgePW) {
		t.Fatalf("a wrong pin stored an account or echoed the password: %s", body)
	}

	res, _ = r.post(connect.ProtonPath, r.form(bridgePW, r.mail.Fingerprint))
	r.wantStatus(res, http.StatusSeeOther)
	accts := r.stored()
	if len(accts) != 1 || accts[0].Address != aliceAddr || accts[0].SendEnabled || accts[0].Status != store.StatusOK {
		t.Fatalf("stored %+v, want one proton account with send off", accts)
	}
	blob, err := r.seal.Open(context.Background(), accts[0].RefreshToken, envelope.Context{Owner: owner, AccountID: accts[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	cred, err := smtpimap.ParseCredential(blob)
	if err != nil || cred.CertSHA256 != r.mail.Fingerprint || cred.Password != bridgePW || cred.Username != aliceAddr {
		t.Fatalf("sealed credential = %v, %v", cred, err)
	}
	if strings.Contains(string(accts[0].RefreshToken), bridgePW) {
		t.Fatal("the stored credential holds the password in the clear")
	}
}

// TestProtonHostFromConfigNotForm: host, port and security fields in the post
// are ignored. The connection goes to the configured endpoints and the sealed
// credential records them.
func TestProtonHostFromConfigNotForm(t *testing.T) {
	r := newProtonRig(t)
	f := r.form(bridgePW, r.mail.Fingerprint)
	for k, v := range map[string]string{
		"imap_host": "imap.evil.example", "smtp_host": "smtp.evil.example", "imap_port": "993", "smtp_port": "465",
		"imap_security": "ssl", "smtp_security": "ssl", "host": "evil.example", "port": "25",
	} {
		f.Set(k, v)
	}
	res, _ := r.post(connect.ProtonPath, f)
	r.wantStatus(res, http.StatusSeeOther)
	imap := net.JoinHostPort(smtpimaptest.Host, strconv.Itoa(r.mail.IMAPPort))
	smtp := net.JoinHostPort(smtpimaptest.Host, strconv.Itoa(r.mail.SMTPPort))
	for _, addr := range r.dialed() {
		if addr != imap && addr != smtp {
			t.Errorf("dialed %s, want only %s and %s", addr, imap, smtp)
		}
	}
	accts := r.stored()
	if len(accts) != 1 {
		t.Fatalf("stored %d accounts", len(accts))
	}
	blob, err := r.seal.Open(context.Background(), accts[0].RefreshToken, envelope.Context{Owner: owner, AccountID: accts[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	cred, _ := smtpimap.ParseCredential(blob)
	if cred.IMAPHost != smtpimaptest.Host || cred.SMTPHost != smtpimaptest.Host || cred.IMAPPort != r.mail.IMAPPort || cred.SMTPPort != r.mail.SMTPPort ||
		cred.IMAPSecurity != smtpimap.SecuritySTARTTLS || cred.SMTPSecurity != smtpimap.SecuritySTARTTLS {
		t.Fatalf("sealed endpoints = %v, want the configured ones", cred)
	}
}

// TestProtonWrongBridgePasswordStoresNothing: a refused login is a 401 that
// echoes nothing and stores nothing.
func TestProtonWrongBridgePasswordStoresNothing(t *testing.T) {
	r := newProtonRig(t)
	res, body := r.post(connect.ProtonPath, r.form("not-the-password", r.mail.Fingerprint))
	r.wantStatus(res, http.StatusUnauthorized)
	if len(r.stored()) != 0 || strings.Contains(body, "not-the-password") || !strings.Contains(body, "Nothing was saved") {
		t.Fatalf("stored %d, body = %s", len(r.stored()), body)
	}
}

// TestProtonFormChecksFields: a missing or malformed login is named without its
// value and reaches no network.
func TestProtonFormChecksFields(t *testing.T) {
	r := newProtonRig(t)
	for name, f := range map[string]url.Values{
		"no username":    {"password": {bridgePW}},
		"not an address": {"username": {"alice"}, "password": {bridgePW}},
		"no password":    {"username": {aliceAddr}},
	} {
		res, body := r.post(connect.ProtonPath, f)
		r.wantStatus(res, http.StatusBadRequest)
		if !strings.Contains(body, "Bridge") || strings.Contains(body, bridgePW) {
			t.Errorf("%s: body = %s", name, body)
		}
	}
	res, _ := r.post(connect.ProtonPath, r.form(bridgePW, "not-hex"))
	r.wantStatus(res, http.StatusBadRequest)
	if len(r.dialed()) != 0 || len(r.stored()) != 0 {
		t.Errorf("a bad form dialed %v and stored %d", r.dialed(), len(r.stored()))
	}
}

// TestProtonRouteHiddenWithFlagOff: with email.proton.enabled off the route is a
// 404 even when the Bridge endpoints are configured, and nothing is dialed.
func TestProtonRouteHiddenWithFlagOff(t *testing.T) {
	var dialed int
	r := newRigWith(t, true, func(d *connect.Deps) {
		d.ProtonConnect = &connect.ProtonDeps{
			IMAPHost: "bridge.example", IMAPPort: 1143, IMAPSecurity: "starttls", SMTPHost: "bridge.example", SMTPPort: 1025, SMTPSecurity: "starttls",
			Dialer: func(context.Context, string, string) (net.Conn, error) { dialed++; return nil, errors.New("no") },
		}
	})
	res, _ := r.post(connect.ProtonPath, url.Values{"username": {aliceAddr}, "password": {bridgePW}})
	r.wantStatus(res, http.StatusNotFound)
	if dialed != 0 {
		t.Errorf("flag off dialed %d times", dialed)
	}
	if e := protonEntry(t, r); e.Availability != connect.ComingSoon || e.Connect != "" {
		t.Errorf("flag-off entry = %+v", e)
	}
}

// TestProtonEntryAdvertisesPinnedForm: with the flag on, the catalog row says its
// form confirms a fingerprint, so the workspace opens the Proton form.
func TestProtonEntryAdvertisesPinnedForm(t *testing.T) {
	r := newProtonRig(t)
	if e := protonEntry(t, r.rig); e.Availability != connect.Active || e.Connect != connect.ConnectKindPinned {
		t.Fatalf("flag-on entry = %+v", e)
	}
}

// TestProtonDialAllowlist: only the configured IMAP and SMTP endpoints can be
// dialed. Anything else, including the right host on another port, is refused
// before the underlying dialer is called.
func TestProtonDialAllowlist(t *testing.T) {
	var called []string
	d := &connect.ProtonDeps{
		IMAPHost: "bridge.example", IMAPPort: 1143, SMTPHost: "gw.example", SMTPPort: 1025,
		Dialer: func(_ context.Context, _, addr string) (net.Conn, error) {
			called = append(called, addr)
			return nil, errors.New("fake dialer")
		},
	}
	dial := d.AllowedDial()
	for _, ok := range []string{"bridge.example:1143", "gw.example:1025"} {
		if _, err := dial(context.Background(), "tcp", ok); err == nil || !strings.Contains(err.Error(), "fake dialer") {
			t.Errorf("%s: err = %v, want the fake dialer's", ok, err)
		}
	}
	for _, bad := range []string{"bridge.example:1025", "gw.example:1143", "bridge.example:22", "evil.example:1143", "127.0.0.1:1143", "bridge.example"} {
		if _, err := dial(context.Background(), "tcp", bad); err == nil || strings.Contains(err.Error(), "fake dialer") {
			t.Errorf("%s: err = %v, want a refusal before dialing", bad, err)
		}
	}
	if len(called) != 2 {
		t.Errorf("underlying dialer called with %v, want the two configured endpoints", called)
	}
}

// TestProtonDepsRejectBadConfig: a flag-on deployment with unusable endpoints
// fails Validate (and so connect.New) instead of serving a form that cannot work.
func TestProtonDepsRejectBadConfig(t *testing.T) {
	good := connect.ProtonDeps{IMAPHost: "b.example", IMAPPort: 1143, IMAPSecurity: "starttls", SMTPHost: "b.example", SMTPPort: 1025, SMTPSecurity: "starttls"}
	bad := map[string]func(*connect.ProtonDeps){
		"host with a port": func(d *connect.ProtonDeps) { d.IMAPHost = "b.example:1143" },
		"empty host":       func(d *connect.ProtonDeps) { d.SMTPHost = "" },
		"port zero":        func(d *connect.ProtonDeps) { d.SMTPPort = 0 },
		"unknown security": func(d *connect.ProtonDeps) { d.IMAPSecurity = "plain" },
	}
	for name, mod := range bad {
		d := good
		mod(&d)
		if err := d.Validate(); err == nil {
			t.Errorf("%s: Validate accepted it", name)
		}
	}
	if err := good.Validate(); err != nil {
		t.Errorf("good config: %v", err)
	}
}
