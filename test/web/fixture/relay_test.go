package main

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/email/fake"
)

func TestTheRelayRefusesANonLocalSMTPHost(t *testing.T) {
	for _, a := range []string{"127.0.0.1:1025", "[::1]:1025", "localhost:1025", "mail.localhost:1025", "mailpit:1025"} {
		if err := checkSMTP(a); err != nil {
			t.Errorf("checkSMTP(%q) = %v, want nil", a, err)
		}
	}
	for _, a := range []string{"smtp.gmail.com:587", "mailpit.example.com:1025", "10.0.0.5:25", "localhost.changefabric.org:25", "mailpit", ""} {
		if checkSMTP(a) == nil {
			t.Errorf("checkSMTP(%q) = nil, want a refusal", a)
		}
	}
	for _, a := range []string{"8.8.8.8:25", "[2001:4860:4860::8888]:25"} {
		if _, err := localAddr(a); err == nil {
			t.Errorf("localAddr(%q) = nil, want a refusal of a public address", a)
		}
	}
	if got, err := localAddr("127.0.0.1:1025"); err != nil || got != "127.0.0.1:1025" {
		t.Errorf("localAddr(loopback) = %q, %v", got, err)
	}
	if err := relay("smtp.gmail.com:25", []byte("From: a@b.example\r\nTo: c@d.example\r\n\r\nx")); err == nil {
		t.Fatal("relay to a non-local host was attempted")
	}
}

// smtpSink is the least SMTP server that takes one message: enough to see
// what the relay sent.
type smtpSink struct {
	mu   sync.Mutex
	rcpt []string
	data string
}

func startSink(t *testing.T) (string, *smtpSink) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	s := &smtpSink{}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(c)
		}
	}()
	return ln.Addr().String(), s
}

func (s *smtpSink) serve(c net.Conn) {
	defer c.Close()
	r := bufio.NewReader(c)
	say := func(l string) { _, _ = c.Write([]byte(l + "\r\n")) }
	say("220 sink")
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		cmd := strings.ToUpper(strings.TrimSpace(line))
		switch {
		case strings.HasPrefix(cmd, "EHLO"), strings.HasPrefix(cmd, "HELO"):
			say("250 sink")
		case strings.HasPrefix(cmd, "RCPT TO:"):
			s.mu.Lock()
			s.rcpt = append(s.rcpt, strings.Trim(strings.TrimSpace(line)[8:], "<>"))
			s.mu.Unlock()
			say("250 ok")
		case cmd == "DATA":
			say("354 go")
			var b strings.Builder
			for {
				l, err := r.ReadString('\n')
				if err != nil || l == ".\r\n" {
					break
				}
				b.WriteString(l)
			}
			s.mu.Lock()
			s.data = b.String()
			s.mu.Unlock()
			say("250 ok")
		case cmd == "QUIT":
			say("221 bye")
			return
		default:
			say("250 ok")
		}
	}
}

func TestAnApprovedMailIsRelayedToTheLocalSMTPServer(t *testing.T) {
	addr, sink := startSink(t)
	f := &Server{origin: testOrigin, smtp: addr}
	if err := f.reset(Options{Providers: "google", Corpus: "empty", Enrolled: true}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.stack().Close() })
	id := mailAndApprove(t, f, mailIn{Account: "acct-sending", To: []string{"lee@elsewhere.example"}, Subject: "Relayed", Body: "Hello."})
	if r := call(t, f, http.MethodPost, "/__fixture/send-status?id="+id, nil); r.Code != http.StatusOK {
		t.Fatalf("send-status = %d %s", r.Code, r.Body)
	}
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if strings.Join(sink.rcpt, ",") != "lee@elsewhere.example" || !strings.Contains(sink.data, "Subject: Relayed") {
		t.Fatalf("relayed rcpt %v, data %.200q", sink.rcpt, sink.data)
	}
}

// Two sends on one account, the second landing between the first's delivery
// and its relay: each message is relayed once.
func TestEachSendRelaysItsOwnMessage(t *testing.T) {
	addr, sink := startSink(t)
	fp := fake.New()
	p := relayProvider{Provider: fp, addr: addr, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	msg := func(subject string) []byte {
		return []byte("From: a@b.example\r\nTo: c@d.example\r\nSubject: " + subject + "\r\n\r\nx\r\n")
	}
	fp.SendHook = func() {
		fp.SendHook = nil
		if _, err := fp.SendDraft(context.Background(), msg("second"), ""); err != nil {
			t.Error(err)
		}
	}
	if _, err := p.SendDraft(context.Background(), msg("first"), ""); err != nil {
		t.Fatal(err)
	}
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if !strings.Contains(sink.data, "Subject: first") {
		t.Fatalf("relayed %.120q, want the first send's own message", sink.data)
	}
}

// A server that accepts and never greets: the relay gives up at its deadline
// instead of holding the send open.
func TestAStalledSMTPServerDoesNotHoldTheRelay(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close() // held open, silent
		}
	}()
	old := relayTimeout
	relayTimeout = 200 * time.Millisecond
	defer func() { relayTimeout = old }()
	start := time.Now()
	err = relay(ln.Addr().String(), []byte("From: a@b.example\r\nTo: c@d.example\r\nSubject: s\r\n\r\nx\r\n"))
	if err == nil || time.Since(start) > 2*time.Second {
		t.Fatalf("relay to a stalled server = %v after %s, want a timeout within the deadline", err, time.Since(start))
	}
}
