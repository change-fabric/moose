package smtpimap

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/email/provider"
)

// loginRefuser is a TLS front for a cleartext fixture that answers the first
// refuse LOGIN commands with "NO no such user", as Proton Bridge does while it
// loads the user after a restart. refuse < 0 refuses every login.
type loginRefuser struct {
	port   int
	refuse int
	mu     sync.Mutex
	logins int
}

func (lr *loginRefuser) count() int {
	lr.mu.Lock()
	defer lr.mu.Unlock()
	return lr.logins
}

func newLoginRefuser(t *testing.T, f *fixture, refuse int) *loginRefuser {
	t.Helper()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{f.ca.leaf(t, "localhost")}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	lr := &loginRefuser{port: ln.Addr().(*net.TCPAddr).Port, refuse: refuse}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go lr.serve(c, f.imapPort)
		}
	}()
	return lr
}

func (lr *loginRefuser) serve(c net.Conn, backend int) {
	defer c.Close()
	b, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(backend)))
	if err != nil {
		return
	}
	defer b.Close()
	go func() { _, _ = io.Copy(c, b) }()
	r := bufio.NewReader(c)
	for {
		line, err := r.ReadString('\n')
		if f := strings.Fields(line); len(f) > 1 && strings.EqualFold(f[1], "LOGIN") {
			lr.mu.Lock()
			lr.logins++
			refused := lr.refuse < 0 || lr.logins <= lr.refuse
			lr.mu.Unlock()
			if refused {
				_, _ = io.WriteString(c, fmt.Sprintf("%s NO no such user\r\n", f[0]))
				if err != nil {
					return
				}
				continue
			}
		}
		if _, werr := io.WriteString(b, line); werr != nil || err != nil {
			return
		}
	}
}

func fastRetries(t *testing.T) {
	t.Helper()
	old := loginRetryDelays
	loginRetryDelays = []time.Duration{10 * time.Millisecond, 10 * time.Millisecond}
	t.Cleanup(func() { loginRetryDelays = old })
}

func refusedProvider(t *testing.T, refuse int) (*Provider, *loginRefuser) {
	t.Helper()
	fastRetries(t)
	f := newFixture(t, func(o *fixtureOpts) { o.imapPlain = true })
	lr := newLoginRefuser(t, f, refuse)
	cfg := f.config()
	cfg.IMAPPort = lr.port
	p, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return p, lr
}

// TestLoginNoSuchUserIsRetried: Bridge answering "no such user" just after a
// restart is retried, and the call succeeds once the user has loaded.
func TestLoginNoSuchUserIsRetried(t *testing.T) {
	p, lr := refusedProvider(t, 2)
	if _, err := p.ListMailboxes(context.Background()); err != nil {
		t.Fatalf("list after two not-ready logins: %v", err)
	}
	if got := lr.count(); got != 3 {
		t.Errorf("login attempts = %d, want 3", got)
	}
}

// TestLoginRetriesBoundedAndStillFailsMarksReauth: a server that keeps saying
// "no such user" gets exactly three attempts, then the failure is ErrAuth.
func TestLoginRetriesBoundedAndStillFailsMarksReauth(t *testing.T) {
	p, lr := refusedProvider(t, -1)
	_, err := p.ListMailboxes(context.Background())
	if !errors.Is(err, provider.ErrAuth) {
		t.Fatalf("err = %v, want ErrAuth", err)
	}
	if got := lr.count(); got != 3 {
		t.Errorf("login attempts = %d, want 3", got)
	}
}

// TestTransientFailureDoesNotStickAcrossCalls: the provider keeps no failure
// state, so the call after an exhausted one logs in afresh and succeeds.
func TestTransientFailureDoesNotStickAcrossCalls(t *testing.T) {
	p, lr := refusedProvider(t, 3)
	if _, err := p.ListMailboxes(context.Background()); !errors.Is(err, provider.ErrAuth) {
		t.Fatalf("first call err = %v, want ErrAuth", err)
	}
	if _, err := p.ListMailboxes(context.Background()); err != nil {
		t.Fatalf("second call: %v", err)
	}
	if got := lr.count(); got != 4 {
		t.Errorf("login attempts = %d, want 4", got)
	}
}
