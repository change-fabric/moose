//go:build qamail

// Package qamail checks the QA mail stack (deploy/qa-mail) over the wire with
// the client libraries the smtpimap provider uses. Run with `make qa-mail-test`.
//
// The dial target and CA come from MOOSE_QAMAIL_ADDR (host, default maddy) and
// MOOSE_QAMAIL_CA (PEM path). The local containerized runner joins the compose
// network and dials "maddy"; CI dials "localhost". Accounts come from
// MOOSE_QAMAIL_ALICE_PASSWORD and MOOSE_QAMAIL_BOB_PASSWORD.
package qamail

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-sasl"
	"github.com/emersion/go-smtp"
)

const (
	alice = "alice@qa.test"
	bob   = "bob@qa.test"
)

func addrAndCA() (host, caPath string) {
	host = os.Getenv("MOOSE_QAMAIL_ADDR")
	if host == "" {
		host = "maddy"
	}
	return host, os.Getenv("MOOSE_QAMAIL_CA")
}

func password(t *testing.T, user string) string {
	t.Helper()
	key := "MOOSE_QAMAIL_ALICE_PASSWORD"
	if user == bob {
		key = "MOOSE_QAMAIL_BOB_PASSWORD"
	}
	p := os.Getenv(key)
	if p == "" {
		t.Fatalf("%s is not set", key)
	}
	return p
}

func tlsConfig(t *testing.T) *tls.Config {
	t.Helper()
	host, caPath := addrAndCA()
	if caPath == "" {
		t.Fatal("MOOSE_QAMAIL_CA is not set")
	}
	if !filepath.IsAbs(caPath) {
		// A relative path is relative to the module root, so the host and the
		// containerized runner (repo mounted at /src) agree on it.
		caPath = filepath.Join(moduleRoot(t), caPath)
	}
	pem, err := os.ReadFile(caPath)
	if err != nil {
		t.Fatalf("read CA: %v", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		t.Fatal("CA file has no certificates")
	}
	return &tls.Config{RootCAs: pool, ServerName: host, MinVersion: tls.VersionTLS12}
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found above the test directory")
		}
		dir = parent
	}
}

func smtpAddr() string { h, _ := addrAndCA(); return net.JoinHostPort(h, "587") }
func imapAddr() string { h, _ := addrAndCA(); return net.JoinHostPort(h, "993") }

func dialSMTP(t *testing.T) *smtp.Client {
	t.Helper()
	c, err := smtp.DialStartTLS(smtpAddr(), tlsConfig(t))
	if err != nil {
		t.Fatalf("dial submission with STARTTLS and a verified certificate: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	// go-smtp starts the TLS handshake lazily; force it so the certificate is
	// verified here.
	if err := c.Noop(); err != nil {
		t.Fatalf("TLS handshake and certificate verification: %v", err)
	}
	return c
}

func authedSMTP(t *testing.T, user string) *smtp.Client {
	t.Helper()
	c := dialSMTP(t)
	if err := c.Auth(sasl.NewPlainClient("", user, password(t, user))); err != nil {
		t.Fatalf("auth %s: %v", user, err)
	}
	return c
}

func wantSMTPCode(t *testing.T, err error, code int, enhanced string) {
	t.Helper()
	var se *smtp.SMTPError
	if !errors.As(err, &se) {
		t.Fatalf("want SMTP error %d, got %v", code, err)
	}
	if se.Code != code {
		t.Fatalf("want code %d, got %d %v", code, se.Code, se)
	}
	if enhanced != "" && fmt.Sprintf("%d.%d.%d", se.EnhancedCode[0], se.EnhancedCode[1], se.EnhancedCode[2]) != enhanced {
		t.Fatalf("want enhanced code %s, got %v (%v)", enhanced, se.EnhancedCode, se)
	}
}

func TestAddressAndCAFromEnv(t *testing.T) {
	t.Setenv("MOOSE_QAMAIL_ADDR", "")
	if h, _ := addrAndCA(); h != "maddy" {
		t.Fatalf("default host = %q, want maddy", h)
	}
	t.Setenv("MOOSE_QAMAIL_ADDR", "localhost")
	t.Setenv("MOOSE_QAMAIL_CA", "/some/ca.pem")
	h, ca := addrAndCA()
	if h != "localhost" || ca != "/some/ca.pem" {
		t.Fatalf("got %q %q", h, ca)
	}
	if smtpAddr() != "localhost:587" || imapAddr() != "localhost:993" {
		t.Fatalf("addresses %q %q", smtpAddr(), imapAddr())
	}
}

func TestAuthBothAccountsVerifiedTLS(t *testing.T) {
	for _, user := range []string{alice, bob} {
		c := authedSMTP(t, user)
		if st, ok := c.TLSConnectionState(); !ok || !st.HandshakeComplete || st.Version < tls.VersionTLS12 {
			t.Fatalf("%s: submission not on TLS 1.2+: %+v", user, st)
		}
		ic, err := imapclient.DialTLS(imapAddr(), &imapclient.Options{TLSConfig: tlsConfig(t)})
		if err != nil {
			t.Fatalf("imaps dial: %v", err)
		}
		if err := ic.Login(user, password(t, user)).Wait(); err != nil {
			t.Fatalf("imap login %s: %v", user, err)
		}
		_ = ic.Logout().Wait()
		_ = ic.Close()
	}
	// A client that does not trust the dev CA must fail verification.
	host, _ := addrAndCA()
	c, err := smtp.DialStartTLS(smtpAddr(), &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12})
	if err == nil {
		defer c.Close()
		err = c.Noop()
	}
	if err == nil {
		t.Fatal("submission accepted a client that does not trust the CA")
	}
}

func TestUnauthenticatedSubmissionRefused(t *testing.T) {
	c := dialSMTP(t)
	err := c.SendMail(alice, []string{bob}, strings.NewReader("Subject: x\r\n\r\nhi\r\n"))
	if err == nil {
		t.Fatal("unauthenticated submission was accepted")
	}
}

// rawEHLO opens a plaintext connection and returns it with the reader after
// the banner and EHLO reply.
func rawEHLO(t *testing.T) (net.Conn, *textproto.Conn) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", smtpAddr(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	tp := textproto.NewConn(conn)
	if _, _, err := tp.ReadResponse(220); err != nil {
		t.Fatalf("banner: %v", err)
	}
	if err := tp.PrintfLine("EHLO test.local"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := tp.ReadResponse(250); err != nil {
		t.Fatalf("ehlo: %v", err)
	}
	return conn, tp
}

func TestCleartextAuthRefused(t *testing.T) {
	_, tp := rawEHLO(t)
	cred := base64.StdEncoding.EncodeToString([]byte("\x00" + alice + "\x00" + password(t, alice)))
	if err := tp.PrintfLine("AUTH PLAIN %s", cred); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(io.LimitReader(tp.R, 512)).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(line, "235") || !(line[0] == '4' || line[0] == '5') {
		t.Fatalf("AUTH before STARTTLS was not refused: %q", line)
	}
}

func TestBadPasswordRefused(t *testing.T) {
	c := dialSMTP(t)
	if err := c.Auth(sasl.NewPlainClient("", alice, "not-the-password")); err == nil {
		t.Fatal("bad password accepted")
	}
	ic, err := imapclient.DialTLS(imapAddr(), &imapclient.Options{TLSConfig: tlsConfig(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer ic.Close()
	if err := ic.Login(alice, "not-the-password").Wait(); err == nil {
		t.Fatal("imap bad password accepted")
	}
}

func rcptErr(t *testing.T, from string, rcpts ...string) error {
	t.Helper()
	c := authedSMTP(t, alice)
	if err := c.Mail(from, nil); err != nil {
		return err
	}
	for _, r := range rcpts {
		if err := c.Rcpt(r, nil); err != nil {
			return err
		}
	}
	return nil
}

func TestUnknownRecipientRejected550(t *testing.T) {
	wantSMTPCode(t, rcptErr(t, alice, "carol@qa.test"), 550, "5.7.1")
}

func TestOffDomainRecipientRejected(t *testing.T) {
	wantSMTPCode(t, rcptErr(t, alice, "x@example.com"), 550, "5.7.1")
}

func TestMixedEnvelopeRefusesExternal(t *testing.T) {
	c := authedSMTP(t, alice)
	if err := c.Mail(alice, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Rcpt(bob, nil); err != nil {
		t.Fatalf("bob refused: %v", err)
	}
	wantSMTPCode(t, c.Rcpt("x@example.com", nil), 550, "5.7.1")
}

func TestSenderMustMatchLogin(t *testing.T) {
	// One SendMail on a fresh authenticated connection: a failure here can only
	// be the sender policy, not a second MAIL FROM inside an open transaction.
	c := authedSMTP(t, alice)
	err := c.SendMail(bob, []string{alice}, strings.NewReader("From: "+bob+"\r\nSubject: spoof\r\n\r\nx\r\n"))
	if err == nil {
		t.Fatal("alice submitting as bob was accepted")
	}
	var se *smtp.SMTPError
	if !errors.As(err, &se) || se.Code < 500 {
		t.Fatalf("want a permanent SMTP refusal, got %v", err)
	}
}

func TestDeliveryAliceToBob(t *testing.T) {
	subject := fmt.Sprintf("qamail-%d", time.Now().UnixNano())
	c := authedSMTP(t, alice)
	msg := "From: " + alice + "\r\nTo: " + bob + "\r\nSubject: " + subject + "\r\n\r\nhello\r\n"
	if err := c.SendMail(alice, []string{bob}, strings.NewReader(msg)); err != nil {
		t.Fatalf("send: %v", err)
	}
	ic, err := imapclient.DialTLS(imapAddr(), &imapclient.Options{TLSConfig: tlsConfig(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer ic.Close()
	if err := ic.Login(bob, password(t, bob)).Wait(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := ic.Select("INBOX", nil).Wait(); err != nil {
			t.Fatal(err)
		}
		// Search for this run's unique subject: the data volume can hold older
		// messages when the stack was not torn down.
		found, err := ic.Search(&imap.SearchCriteria{
			Header: []imap.SearchCriteriaHeaderField{{Key: "Subject", Value: subject}},
		}, nil).Wait()
		if err != nil {
			t.Fatal(err)
		}
		if len(found.AllSeqNums()) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("message %q never reached bob's INBOX", subject)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// dockerAPI talks to the Docker Engine over its unix socket, so the test runs
// the same in the golang container (socket mounted) and natively in CI.
type dockerAPI struct{ hc *http.Client }

func newDockerAPI(t *testing.T) *dockerAPI {
	t.Helper()
	sock := os.Getenv("MOOSE_QAMAIL_DOCKER_SOCK")
	if sock == "" {
		sock = "/var/run/docker.sock"
	}
	if _, err := os.Stat(sock); err != nil {
		t.Fatalf("docker socket %s: %v (set MOOSE_GO_DOCKER_SOCK=1 for the containerized runner)", sock, err)
	}
	return &dockerAPI{hc: &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		}},
	}}
}

func (d *dockerAPI) do(t *testing.T, method, path, body string) []byte {
	t.Helper()
	req, _ := http.NewRequest(method, "http://docker"+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := d.hc.Do(req)
	if err != nil {
		t.Fatalf("docker %s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		t.Fatalf("docker %s %s: %d %s", method, path, resp.StatusCode, b)
	}
	return b
}

// exec runs argv in the container and returns its exit code and output.
func (d *dockerAPI) exec(t *testing.T, container string, argv ...string) (int, string) {
	t.Helper()
	cmd, _ := json.Marshal(argv)
	out := d.do(t, "POST", "/containers/"+container+"/exec",
		fmt.Sprintf(`{"AttachStdout":true,"AttachStderr":true,"Cmd":%s}`, cmd))
	var created struct{ Id string }
	if err := json.Unmarshal(out, &created); err != nil {
		t.Fatal(err)
	}
	stream := d.do(t, "POST", "/exec/"+created.Id+"/start", `{"Detach":false}`)
	var info struct{ ExitCode int }
	if err := json.Unmarshal(d.do(t, "GET", "/exec/"+created.Id+"/json", ""), &info); err != nil {
		t.Fatal(err)
	}
	return info.ExitCode, string(stream)
}

// TestNoOutboundFromContainer proves maddy cannot open new outbound
// connections. The control is qa-mail-peer, a container on an ordinary
// masqueraded network: it must reach a public address, so a failure from maddy
// is the network config and not a machine without internet. Maddy must fail to
// reach the same addresses, and the peer's own listener.
func TestNoOutboundFromContainer(t *testing.T) {
	d := newDockerAPI(t)
	if code, out := d.exec(t, "qa-mail-maddy", "sh", "-c", "echo control"); code != 0 || !strings.Contains(out, "control") {
		t.Fatalf("control exec in maddy failed: %d %q", code, out)
	}
	const public = "1.1.1.1 443"
	if code, out := d.exec(t, "qa-mail-peer", "sh", "-c", "nc -w 5 "+public+" </dev/null"); code != 0 {
		t.Fatalf("control: the peer cannot reach %s (%d %q); this host has no outbound internet to test against", public, code, out)
	}
	for _, target := range []string{public, "8.8.8.8 53", "192.0.2.1 25"} {
		code, out := d.exec(t, "qa-mail-maddy", "sh", "-c", "nc -w 3 "+target+" </dev/null")
		if code == 0 {
			t.Fatalf("maddy connected out to %s (%q)", target, out)
		}
	}
}
