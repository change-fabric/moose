package main

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/mail"
	"net/smtp"
	"strings"
	"time"

	"github.com/change-fabric/moose/internal/email/fake"
	"github.com/change-fabric/moose/internal/email/provider"
)

// mailpitService is the compose service name of the sandbox's Mailpit.
const mailpitService = "mailpit"

// checkSMTP refuses any relay host but a local one: a loopback address,
// localhost, *.localhost or the compose Mailpit service. The relay carries
// whatever a test sends, so it must never reach a real mail server.
func checkSMTP(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("fixture: smtp relay %q: %w", addr, err)
	}
	h := strings.ToLower(host)
	if ip := net.ParseIP(h); ip != nil && ip.IsLoopback() {
		return nil
	}
	if h == "localhost" || strings.HasSuffix(h, ".localhost") || h == mailpitService {
		return nil
	}
	return fmt.Errorf("fixture: smtp relay %q is not local (loopback, localhost, *.localhost or %s)", addr, mailpitService)
}

// relayProvider is a fake provider that also hands every delivered message to
// a local SMTP server (Mailpit), so a person or agent can read the outbox.
type relayProvider struct {
	*fake.Provider
	addr string
	log  *slog.Logger
}

// SendDraft delivers as the fake does, then relays. A relay failure is logged,
// not returned: the fake mailbox is the record of the send.
func (p relayProvider) SendDraft(ctx context.Context, raw []byte, threadID string) (provider.SentMessage, error) {
	res, err := p.Provider.SendDraft(ctx, raw, threadID)
	if err != nil {
		return res, err
	}
	// Another send may have landed since; relay this call's own message.
	for _, m := range p.SentMessages() {
		if m.Result.MessageID == res.MessageID {
			if err := relay(p.addr, m.Raw); err != nil {
				p.log.Warn("fixture: smtp relay", "err", err.Error())
			}
			break
		}
	}
	return res, nil
}

// relay sends raw to addr over plain SMTP, to the To, Cc and Bcc recipients.
func relay(addr string, raw []byte) error {
	if err := checkSMTP(addr); err != nil {
		return err
	}
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return err
	}
	from, err := mail.ParseAddress(msg.Header.Get("From"))
	if err != nil {
		return err
	}
	var to []string
	for _, h := range []string{"To", "Cc", "Bcc"} {
		list, _ := msg.Header.AddressList(h)
		for _, a := range list {
			to = append(to, a.Address)
		}
	}
	dial, err := localAddr(addr)
	if err != nil {
		return err
	}
	return sendSMTP(dial, from.Address, to, raw)
}

// relayTimeout bounds one whole relay, so a stalled SMTP server cannot hold a
// send open past the engine's dispatch timeout.
var relayTimeout = 5 * time.Second

// sendSMTP is smtp.SendMail with one deadline over the connection.
func sendSMTP(addr, from string, to []string, raw []byte) error {
	conn, err := net.DialTimeout("tcp", addr, relayTimeout)
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(relayTimeout)); err != nil {
		return err
	}
	host, _, _ := net.SplitHostPort(addr)
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		return err
	}
	defer c.Close()
	if err := c.Mail(from); err != nil {
		return err
	}
	for _, r := range to {
		if err := c.Rcpt(r); err != nil {
			return err
		}
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(raw); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

// localAddr resolves addr's host and returns an ip:port to dial, refusing
// unless every address it resolves to is loopback or private (a Docker
// network). The relay dials that address, so a later lookup cannot move it.
func localAddr(addr string) (string, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", err
	}
	ips, err := net.LookupIP(host)
	if err != nil {
		return "", fmt.Errorf("fixture: smtp relay %q: %w", addr, err)
	}
	for _, ip := range ips {
		if !ip.IsLoopback() && !ip.IsPrivate() {
			return "", fmt.Errorf("fixture: smtp relay %q resolves to %s, which is not loopback or private", addr, ip)
		}
	}
	return net.JoinHostPort(ips[0].String(), port), nil
}
