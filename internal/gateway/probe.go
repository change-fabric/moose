package gateway

import (
	"bufio"
	"context"
	"errors"
	"net"
	"strconv"
	"strings"
	"time"
)

type bridgeState string

const (
	stateOK        bridgeState = "ok"
	stateDown      bridgeState = "down"
	stateSignedOut bridgeState = "signed_out"
	stateSyncing   bridgeState = "syncing"
	stateNoBanner  bridgeState = "no_banner"
	stateBadBanner bridgeState = "unexpected_banner"
)

// message is the text a client sees. It names the cause and the next step.
func (s bridgeState) message() string {
	switch s {
	case stateDown:
		return "Proton Bridge is not reachable on the Mac Mini (not running or refusing connections)"
	case stateSignedOut:
		return "Proton Bridge is signed out; sign in to Bridge on the Mac Mini"
	case stateSyncing:
		return "Proton Bridge is still syncing; retry later"
	case stateNoBanner:
		return "Proton Bridge accepted the connection but sent no greeting in time; retry shortly"
	case stateBadBanner:
		return "Proton Bridge sent an unexpected greeting; check Bridge on the Mac Mini"
	}
	return "Proton Bridge is available"
}

// dialBanner connects to Bridge and reads its greeting. On success it returns
// the open connection and the greeting bytes to hand to the client.
func (g *Gateway) dialBanner(ctx context.Context, s *service) (net.Conn, []byte, bridgeState) {
	d := net.Dialer{Timeout: g.o.Dial}
	addr := net.JoinHostPort(g.o.UpstreamHost, strconv.Itoa(s.upstream))
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, nil, stateDown
	}
	_ = c.SetReadDeadline(time.Now().Add(g.o.Banner))
	raw, err := readGreeting(bufio.NewReaderSize(c, 2048), s.name)
	if err != nil {
		c.Close()
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			return nil, nil, stateNoBanner
		}
		return nil, nil, stateDown
	}
	_ = c.SetReadDeadline(time.Time{})
	if st := classify(string(raw), s.name); st != stateOK {
		c.Close()
		return nil, nil, st
	}
	return c, raw, stateOK
}

// readGreeting reads one IMAP greeting line, or an SMTP greeting including
// continuation lines ("220-...").
func readGreeting(r *bufio.Reader, kind string) ([]byte, error) {
	var out []byte
	for len(out) < 4096 {
		line, err := r.ReadBytes('\n')
		out = append(out, line...)
		if err != nil {
			return out, err
		}
		if kind == "imap" || len(line) < 4 || line[3] != '-' {
			return out, nil
		}
	}
	return out, nil
}

// classify maps greeting text to a state. The phrases are what we expect
// from Bridge and are UNVERIFIED against a real signed-out or syncing Bridge;
// a well-formed greeting that matches none of them counts as available.
func classify(banner, kind string) bridgeState {
	l := strings.ToLower(banner)
	switch {
	case strings.Contains(l, "sync"):
		return stateSyncing
	case strings.Contains(l, "signed out"), strings.Contains(l, "logged out"),
		strings.Contains(l, "not signed in"), strings.Contains(l, "no account"):
		return stateSignedOut
	}
	if kind == "imap" && strings.HasPrefix(banner, "* OK") {
		return stateOK
	}
	if kind == "smtp" && strings.HasPrefix(banner, "220") {
		return stateOK
	}
	return stateBadBanner
}

// probe checks Bridge on one port without counting against the cap.
func (g *Gateway) probe(ctx context.Context, s *service) bridgeState {
	c, _, st := g.dialBanner(ctx, s)
	if c != nil {
		c.Close()
	}
	return st
}
