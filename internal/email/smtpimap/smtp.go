package smtpimap

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/mail"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/emersion/go-sasl"
	"github.com/emersion/go-smtp"

	"github.com/change-fabric/moose/internal/email/provider"
)

// SendDraft submits raw over SMTP and then files a copy in the Sent mailbox.
// Exactly raw goes out, except that the Bcc header is removed: Bcc recipients
// are in the envelope only. A definite refusal (5xx on MAIL, RCPT or the final
// DATA reply) is ErrSendRejected; a connection lost after DATA is returned as
// is, because the message may have been delivered. A failed Sent copy is logged
// and does not fail the send.
func (p *Provider) SendDraft(ctx context.Context, raw []byte, threadID string) (provider.SentMessage, error) {
	sent, err := p.submitApproved(ctx, raw)
	if err != nil {
		return provider.SentMessage{}, err
	}
	if err := p.appendSent(ctx, raw); err != nil {
		id := p.cfg.AccountID
		if id == "" {
			id = "unknown"
		}
		log.Printf("smtpimap: Sent copy not filed for account %s", id)
	}
	return sent, nil
}

// submitApproved parses raw for its recipients and Message-ID, submits it
// over SMTP with Bcc stripped from the header, and returns the sent ids. It
// files no Sent copy; SendDraft and SubmitRaw share it.
func (p *Provider) submitApproved(ctx context.Context, raw []byte) (provider.SentMessage, error) {
	hdr, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return provider.SentMessage{}, fmt.Errorf("%w: message does not parse: %v", provider.ErrRejected, err)
	}
	msgID := strings.TrimSpace(hdr.Header.Get("Message-Id"))
	if msgID == "" {
		// The approved bytes carry no Message-ID (the submission server adds
		// one), and adding it would break byte-exactness. The id returned is
		// then a stable digest of the approved bytes, not a header value.
		sum := sha256.Sum256(raw)
		msgID = "<" + hex.EncodeToString(sum[:16]) + "@smtpimap.moose>"
	}
	var rcpts []string
	seen := map[string]bool{}
	for _, h := range []string{"To", "Cc", "Bcc"} {
		list, err := hdr.Header.AddressList(h)
		if err != nil && !errors.Is(err, mail.ErrHeaderNotPresent) {
			return provider.SentMessage{}, fmt.Errorf("%w: %s header: %v", provider.ErrRejected, h, err)
		}
		for _, a := range list {
			k := strings.ToLower(a.Address)
			if !seen[k] {
				seen[k] = true
				rcpts = append(rcpts, a.Address)
			}
		}
	}
	if len(rcpts) == 0 {
		return provider.SentMessage{}, fmt.Errorf("%w: message has no recipients", provider.ErrRejected)
	}
	if err := p.submit(ctx, rcpts, stripBcc(raw)); err != nil {
		return provider.SentMessage{}, err
	}
	thread := threadIDFromHeader(hdr.Header)
	if thread == "" {
		thread = b64.EncodeToString([]byte(msgID))
	}
	return provider.SentMessage{MessageID: msgID, ThreadID: thread}, nil
}

// smtpAuth dials the submission port, secures it (implicit TLS, or STARTTLS which is required,
// verified TLS 1.2 or newer) and authenticates with AUTH PLAIN. The returned
// release func must be called when the client is done.
func (p *Provider) smtpAuth(ctx context.Context) (*smtp.Client, func(), error) {
	conn, release, err := p.dial(ctx, p.cfg.SMTPHost, p.cfg.SMTPPort)
	if err != nil {
		return nil, nil, err
	}
	var c *smtp.Client
	if p.cfg.smtpSecurity() == SecuritySSL {
		tc := tls.Client(conn, p.tlsConfig(p.cfg.SMTPHost))
		if err := tc.HandshakeContext(ctx); err != nil {
			_ = conn.Close()
			release()
			return nil, nil, fmt.Errorf("smtpimap: smtps tls: %w", err)
		}
		c = smtp.NewClient(tc)
	} else {
		c, err = smtp.NewClientStartTLS(conn, p.tlsConfig(p.cfg.SMTPHost))
		if err != nil {
			_ = conn.Close()
			release()
			if strings.Contains(err.Error(), "doesn't support STARTTLS") {
				return nil, nil, ErrStartTLSRequired
			}
			return nil, nil, mapSMTP(ctx, "starttls", err)
		}
	}
	done := func() { _ = c.Close(); release() }
	// go-smtp starts the handshake on the next command, so force it here: the
	// chain and hostname are verified before any credential is written.
	if err := c.Noop(); err != nil {
		done()
		return nil, nil, mapSMTP(ctx, "tls", err)
	}
	if st, ok := c.TLSConnectionState(); !ok || !st.HandshakeComplete || st.Version < tls.VersionTLS12 {
		done()
		return nil, nil, errors.New("smtpimap: SMTP connection is not TLS 1.2 or newer")
	}
	if !c.SupportsAuth("PLAIN") {
		done()
		return nil, nil, fmt.Errorf("%w: SMTP server does not offer AUTH PLAIN", provider.ErrAuth)
	}
	if err := c.Auth(sasl.NewPlainClient("", p.cfg.Username, p.cfg.Password)); err != nil {
		done()
		return nil, nil, mapSMTP(ctx, "auth", err)
	}
	return c, done, nil
}

// submit speaks SMTP submission: STARTTLS (required), verified TLS 1.2 or
// newer, AUTH PLAIN, then MAIL, RCPT and DATA. It never uses net/smtp.SendMail,
// which upgrades to TLS only if the server offers it.
func (p *Provider) submit(ctx context.Context, rcpts []string, msg []byte) error {
	c, done, err := p.smtpAuth(ctx)
	if err != nil {
		return err
	}
	defer done()
	if err := c.Mail(p.cfg.Address, nil); err != nil {
		return mapSMTP(ctx, "mail", err)
	}
	for _, r := range rcpts {
		if err := c.Rcpt(r, nil); err != nil {
			return mapSMTP(ctx, "rcpt", err)
		}
	}
	w, err := c.Data()
	if err != nil {
		return mapSMTP(ctx, "data", err)
	}
	if _, err := w.Write(msg); err != nil {
		return fmt.Errorf("smtpimap: smtp data write: %w", err)
	}
	if err := w.Close(); err != nil {
		var se *smtp.SMTPError
		if errors.As(err, &se) {
			return mapSMTP(ctx, "data", err)
		}
		// No reply to the final dot: the server may have queued the message.
		return fmt.Errorf("smtpimap: no reply after DATA, delivery unknown: %w", err)
	}
	_ = c.Quit()
	return nil
}

var retryAfterRe = regexp.MustCompile(`(?i)retry[- ]after[ :=]*(\d+)`)
var rateWordsRe = regexp.MustCompile(`(?i)rate.?limit|too many|throttl`)

func retryAfterHint(text string) time.Duration {
	if m := retryAfterRe.FindStringSubmatch(text); m != nil {
		if n, err := strconv.Atoi(m[1]); err == nil {
			return time.Duration(n) * time.Second
		}
	}
	return 0
}

// mapSMTP classifies an SMTP failure at a stage of the submission dialogue.
func mapSMTP(ctx context.Context, stage string, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("smtpimap: smtp %s: %w", stage, ctx.Err())
	}
	var se *smtp.SMTPError
	if errors.As(err, &se) {
		transient := se.Code >= 400 && se.Code < 500
		if transient && (se.Code == 421 || se.Code == 452 || se.EnhancedCode[0] == 4 && se.EnhancedCode[1] == 7 || rateWordsRe.MatchString(se.Message)) {
			return &provider.RateLimitError{RetryAfter: retryAfterHint(se.Message), Err: se}
		}
		if se.Code >= 500 {
			switch stage {
			case "auth":
				return fmt.Errorf("%w: smtp: %v", provider.ErrAuth, se)
			case "mail", "rcpt", "data":
				return fmt.Errorf("%w: %w: smtp %s: %v", provider.ErrSendRejected, provider.ErrRejected, stage, se)
			}
		}
	}
	return fmt.Errorf("smtpimap: smtp %s: %w", stage, err)
}

// stripBcc removes the Bcc header (and its folded continuation lines) from the
// header block and leaves every other byte untouched.
func stripBcc(raw []byte) []byte {
	end := headerEnd(raw)
	head, body := raw[:end], raw[end:]
	out := make([]byte, 0, len(raw))
	drop := false
	for len(head) > 0 {
		n := bytes.IndexByte(head, '\n') + 1
		if n == 0 {
			n = len(head)
		}
		line := head[:n]
		head = head[n:]
		if line[0] != ' ' && line[0] != '\t' {
			drop = len(line) >= 4 && strings.EqualFold(string(line[:4]), "bcc:")
		}
		if !drop {
			out = append(out, line...)
		}
	}
	return append(out, body...)
}

// headerEnd is the offset just past the blank line that ends the header block,
// or len(raw) when there is none.
func headerEnd(raw []byte) int {
	crlf := bytes.Index(raw, []byte("\r\n\r\n"))
	lf := bytes.Index(raw, []byte("\n\n"))
	switch {
	case crlf >= 0 && (lf < 0 || crlf < lf):
		return crlf + 4
	case lf >= 0:
		return lf + 2
	}
	return len(raw)
}
