package gateway

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"log/slog"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/auth"
)

type fakeWho struct {
	id  auth.Identity
	err error
}

func (f fakeWho) WhoIs(context.Context, string) (auth.Identity, error) { return f.id, f.err }

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuf) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

// fakeBridge listens on loopback, sends banner and echoes lines.
func fakeBridge(t *testing.T, banner string) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				if banner != "" {
					c.Write([]byte(banner))
				}
				r := bufio.NewReader(c)
				for {
					l, err := r.ReadString('\n')
					if err != nil {
						return
					}
					c.Write([]byte("echo " + l))
				}
			}()
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

// harness starts a Gateway on loopback listeners standing in for tsnet.
type harness struct {
	g      *Gateway
	addrs  []string // requested listen addresses
	logs   *syncBuf
	listen map[string]string // requested addr -> real addr
}

func start(t *testing.T, o Options) *harness {
	t.Helper()
	h := &harness{logs: &syncBuf{}, listen: map[string]string{}}
	var mu sync.Mutex
	o.UpstreamHost = "127.0.0.1"
	o.Log = slog.New(slog.NewJSONHandler(h.logs, nil))
	o.Listen = func(network, addr string) (net.Listener, error) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		mu.Lock()
		h.addrs = append(h.addrs, addr)
		h.listen[addr] = ln.Addr().String()
		mu.Unlock()
		return ln, err
	}
	g, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	h.g = g
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { g.Serve(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	for i := 0; i < 200; i++ {
		mu.Lock()
		n := len(h.listen)
		mu.Unlock()
		if n == 2 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	return h
}

func (h *harness) dial(t *testing.T, port string) net.Conn {
	t.Helper()
	c, err := net.Dial("tcp", h.listen[":"+port])
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	return c
}

var lambda = fakeWho{id: auth.Identity{Node: "lambda-1", Tags: []string{"tag:moose-lambda"}}}

func TestGatewayAllowsOnlyBridgePorts(t *testing.T) {
	ip := fakeBridge(t, "* OK Bridge ready\r\n")
	sp := fakeBridge(t, "220 bridge ESMTP\r\n")
	h := start(t, Options{WhoIs: lambda, IMAPPort: ip, SMTPPort: sp})
	if len(h.addrs) != 2 || h.addrs[0] != ":1143" || h.addrs[1] != ":1025" {
		t.Fatalf("listen addrs = %v", h.addrs)
	}
	c := h.dial(t, "1143")
	line, _ := bufio.NewReader(c).ReadString('\n')
	if line != "* OK Bridge ready\r\n" {
		t.Fatalf("imap banner %q", line)
	}
	c = h.dial(t, "1025")
	line, _ = bufio.NewReader(c).ReadString('\n')
	if line != "220 bridge ESMTP\r\n" {
		t.Fatalf("smtp banner %q", line)
	}
}

func TestGatewayRefusesOtherPeers(t *testing.T) {
	ip := fakeBridge(t, "* OK ready\r\n")
	cases := map[string]fakeWho{
		"wrong tag": {id: auth.Identity{Node: "laptop", Tags: []string{"tag:moose-client"}}},
		"user":      {id: auth.Identity{Node: "phone", Login: "someone@example.com"}},
		"no id":     {err: errors.New("no")},
	}
	for name, w := range cases {
		t.Run(name, func(t *testing.T) {
			h := start(t, Options{WhoIs: w, IMAPPort: ip})
			c := h.dial(t, "1143")
			n, _ := c.Read(make([]byte, 64))
			if n != 0 {
				t.Fatalf("refused peer received %d bytes", n)
			}
			time.Sleep(50 * time.Millisecond)
			if h.g.deniedN.Load() != 1 || !strings.Contains(h.logs.String(), "peer refused") {
				t.Fatalf("denied=%d logs=%s", h.g.deniedN.Load(), h.logs.String())
			}
			if w.id.Node != "" && !strings.Contains(h.logs.String(), w.id.Node) {
				t.Fatalf("log lacks peer identity: %s", h.logs.String())
			}
		})
	}
}

func TestGatewayCapsConnections(t *testing.T) {
	ip := fakeBridge(t, "* OK ready\r\n")
	h := start(t, Options{WhoIs: lambda, IMAPPort: ip, MaxIMAP: 2})
	var held []net.Conn
	for i := 0; i < 2; i++ {
		c := h.dial(t, "1143")
		if l, _ := bufio.NewReader(c).ReadString('\n'); !strings.HasPrefix(l, "* OK") {
			t.Fatalf("conn %d: %q", i, l)
		}
		held = append(held, c)
	}
	start0 := time.Now()
	c := h.dial(t, "1143")
	l, _ := bufio.NewReader(c).ReadString('\n')
	if !strings.HasPrefix(l, "* BYE") || !strings.Contains(l, "busy") {
		t.Fatalf("third conn: %q", l)
	}
	if time.Since(start0) > time.Second {
		t.Fatalf("refusal took %v", time.Since(start0))
	}
	held[0].Close()
	deadline := time.Now().Add(2 * time.Second)
	for {
		c := h.dial(t, "1143")
		l, _ := bufio.NewReader(c).ReadString('\n')
		if strings.HasPrefix(l, "* OK") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("slot never freed: %q", l)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestGatewayMapsBridgeDownAndSyncing(t *testing.T) {
	// A freed ephemeral port can be rebound by another package's test running
	// in parallel, which made this case flaky in CI. Port 1 (tcpmux) is
	// reserved and has no listener.
	dead := 1
	cases := []struct {
		name   string
		banner string
		port   int
		want   string
	}{
		{"down", "", dead, "not reachable"},
		{"syncing", "* OK Bridge is syncing, try later\r\n", 0, "still syncing"},
		{"signed out", "* NO account signed out\r\n", 0, "signed out"},
		{"garbage", "hello\r\n", 0, "unexpected greeting"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			port := tc.port
			if port == 0 {
				port = fakeBridge(t, tc.banner)
			}
			h := start(t, Options{WhoIs: lambda, IMAPPort: port, SMTPPort: port})
			c := h.dial(t, "1143")
			l, _ := bufio.NewReader(c).ReadString('\n')
			if !strings.HasPrefix(l, "* BYE") || !strings.Contains(l, tc.want) {
				t.Fatalf("imap: %q", l)
			}
			c = h.dial(t, "1025")
			l, _ = bufio.NewReader(c).ReadString('\n')
			if !strings.HasPrefix(l, "421 ") || !strings.Contains(l, tc.want) {
				t.Fatalf("smtp: %q", l)
			}
			if st := h.g.Status(context.Background()); st.BridgeReachable || st.BridgeState == "ok" {
				t.Fatalf("status %+v", st)
			}
		})
	}
	t.Run("no greeting", func(t *testing.T) {
		port := fakeBridge(t, "")
		h := start(t, Options{WhoIs: lambda, IMAPPort: port, Banner: 100 * time.Millisecond})
		l, _ := bufio.NewReader(h.dial(t, "1143")).ReadString('\n')
		if !strings.Contains(l, "no greeting") {
			t.Fatalf("%q", l)
		}
	})
}

func TestGatewayStatusReportsCounts(t *testing.T) {
	ip := fakeBridge(t, "* OK ready\r\n")
	h := start(t, Options{WhoIs: lambda, IMAPPort: ip})
	c := h.dial(t, "1143")
	bufio.NewReader(c).ReadString('\n')
	st := h.g.Status(context.Background())
	if !st.BridgeReachable || st.IMAP.Active != 1 || st.IMAP.Max != 3 {
		t.Fatalf("%+v", st)
	}
	if !LoopbackAddr("127.0.0.1:8080") || LoopbackAddr("0.0.0.0:8080") || LoopbackAddr(":8080") || LoopbackAddr("nonsense") {
		t.Fatal("LoopbackAddr wrong")
	}
}

func TestGatewayLogsNoContent(t *testing.T) {
	ip := fakeBridge(t, "* OK ready\r\n")
	h := start(t, Options{WhoIs: lambda, IMAPPort: ip})
	c := h.dial(t, "1143")
	r := bufio.NewReader(c)
	r.ReadString('\n')
	c.Write([]byte("a1 LOGIN planted-user planted-SECRET-pw\r\na2 SEARCH SUBJECT planted-SUBJECT-line\r\n"))
	r.ReadString('\n')
	r.ReadString('\n')
	c.Close()
	deadline := time.Now().Add(2 * time.Second)
	for !strings.Contains(h.logs.String(), "connection closed") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	logs := h.logs.String()
	if !strings.Contains(logs, "connection closed") {
		t.Fatalf("no close log: %s", logs)
	}
	for _, bad := range []string{"planted-SECRET-pw", "planted-SUBJECT-line", "planted-user"} {
		if strings.Contains(logs, bad) {
			t.Fatalf("log leaks %q: %s", bad, logs)
		}
	}
}

func TestGatewayIdleTimeout(t *testing.T) {
	ip := fakeBridge(t, "* OK ready\r\n")
	h := start(t, Options{WhoIs: lambda, IMAPPort: ip, Idle: 150 * time.Millisecond})
	c := h.dial(t, "1143")
	r := bufio.NewReader(c)
	r.ReadString('\n')
	begin := time.Now()
	_, err := r.ReadString('\n')
	if err == nil || time.Since(begin) > 2*time.Second {
		t.Fatalf("conn not closed on idle: err=%v after %v", err, time.Since(begin))
	}
	time.Sleep(50 * time.Millisecond)
	if !strings.Contains(h.logs.String(), "idle timeout") {
		t.Fatalf("logs: %s", h.logs.String())
	}
}

func TestGatewayTotalTimeout(t *testing.T) {
	ip := fakeBridge(t, "* OK ready\r\n")
	h := start(t, Options{WhoIs: lambda, IMAPPort: ip, Idle: 5 * time.Second, Total: 200 * time.Millisecond})
	c := h.dial(t, "1143")
	r := bufio.NewReader(c)
	r.ReadString('\n')
	if _, err := r.ReadString('\n'); err == nil {
		t.Fatal("expected close")
	}
	time.Sleep(50 * time.Millisecond)
	if !strings.Contains(h.logs.String(), "total timeout") {
		t.Fatalf("logs: %s", h.logs.String())
	}
}

func TestGatewayShutdownClosesLiveConnections(t *testing.T) {
	ip := fakeBridge(t, "* OK ready\r\n")
	ctx, cancel := context.WithCancel(context.Background())
	var mu sync.Mutex
	var lns []net.Listener
	g, _ := New(Options{WhoIs: lambda, IMAPPort: ip, UpstreamHost: "127.0.0.1", Idle: time.Hour, Total: time.Hour,
		Listen: func(_, _ string) (net.Listener, error) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			mu.Lock()
			lns = append(lns, ln)
			mu.Unlock()
			return ln, err
		}})
	done := make(chan struct{})
	go func() { g.Serve(ctx); close(done) }()
	for {
		mu.Lock()
		n := len(lns)
		mu.Unlock()
		if n == 2 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	c, _ := net.Dial("tcp", lns[0].Addr().String())
	defer c.Close()
	bufio.NewReader(c).ReadString('\n')
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Serve did not return with a live connection")
	}
}

func TestGatewayWritesNothingToDisk(t *testing.T) {
	ip := fakeBridge(t, "* OK ready\r\n")
	work := t.TempDir()
	t.Chdir(work)
	h := start(t, Options{WhoIs: lambda, IMAPPort: ip})
	c := h.dial(t, "1143")
	r := bufio.NewReader(c)
	r.ReadString('\n')
	c.Write([]byte("a1 SEARCH SUBJECT planted-DISK-subject\r\n"))
	r.ReadString('\n')
	c.Close()
	time.Sleep(100 * time.Millisecond)
	found := 0
	filepath.WalkDir(work, func(p string, d fs.DirEntry, err error) error {
		found++
		if err == nil && !d.IsDir() {
			if b, _ := os.ReadFile(p); strings.Contains(string(b), "planted-DISK-subject") {
				t.Errorf("%s holds forwarded content", p)
			}
		}
		return nil
	})
	if found != 1 { // the root only
		t.Fatalf("gateway created %d entries in its working dir", found-1)
	}
}

func TestGatewayIdleCountsEitherDirection(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	t.Cleanup(func() { ln.Close() })
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		c.Write([]byte("* OK ready\r\n"))
		for i := 0; i < 8; i++ { // 800 ms of download, client silent
			time.Sleep(100 * time.Millisecond)
			c.Write([]byte("chunk\r\n"))
		}
		c.Write([]byte("done\r\n"))
		time.Sleep(time.Second)
	}()
	h := start(t, Options{WhoIs: lambda, IMAPPort: ln.Addr().(*net.TCPAddr).Port, Idle: 300 * time.Millisecond})
	r := bufio.NewReader(h.dial(t, "1143"))
	for {
		l, err := r.ReadString('\n')
		if err != nil {
			t.Fatalf("transfer cut before done: %v", err)
		}
		if l == "done\r\n" {
			return
		}
	}
}

func TestNewRequiresSeams(t *testing.T) {
	if _, err := New(Options{}); err == nil {
		t.Fatal("expected error")
	}
}
