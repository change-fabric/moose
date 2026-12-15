// Package tailnetdial opens TCP connections from moose-email (an AWS Lambda
// with no VPC) to the Proton Bridge gateway over the owner's tailnet.
//
// One tailnet node is started lazily per warm container and reused by every
// call, so only the first dial pays the join. Each step has its own bound so a
// request fails with a named error instead of hanging: ErrTailnetUnavailable
// when this side cannot join or find the peer, ErrGatewayUnreachable when the
// peer is found but does not answer (the Mac Mini is off or asleep).
package tailnetdial

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"
)

// Error codes carried in the messages; callers and tests match them with
// errors.Is on the sentinels.
const (
	CodeTailnetUnavailable   = "tailnet_unavailable"
	CodeGatewayUnreachable   = "proton_gateway_unreachable"
	defaultJoinTimeout       = 10 * time.Second
	defaultPeerLookupTimeout = 5 * time.Second
	defaultDialTimeout       = 5 * time.Second
	// RequestBudget is the longest one request may spend here, including a
	// rejoin; the Lambda timeout is set above it.
	RequestBudget = 30 * time.Second
)

var (
	// ErrTailnetUnavailable means this side could not join the tailnet or find
	// the gateway in the peer list.
	ErrTailnetUnavailable = errors.New(CodeTailnetUnavailable)
	// ErrGatewayUnreachable means the gateway was found but a connection to it
	// failed or timed out.
	ErrGatewayUnreachable = errors.New(CodeGatewayUnreachable)
)

// Dialer opens a connection. It matches smtpimap.Config.Dialer once its Dial
// method is taken as a func.
type Dialer interface {
	Dial(ctx context.Context, network, addr string) (net.Conn, error)
}

// Node is the tailnet node behind a Dialer. The real one wraps tsnet; tests
// inject a fake.
type Node interface {
	// Up joins the tailnet and returns when the node is online.
	Up(ctx context.Context) error
	// PeerAddr resolves a peer host name (as the config names the gateway) to
	// its tailnet IP from the peer list.
	PeerAddr(ctx context.Context, host string) (string, error)
	// Dial opens a connection to a tailnet address.
	Dial(ctx context.Context, network, addr string) (net.Conn, error)
	// Close leaves the tailnet.
	Close() error
}

// NodeFactory builds a node. It runs once per join attempt.
type NodeFactory func(ctx context.Context) (Node, error)

// Options tune the timeouts; zero values use the defaults (join 10 s, peer
// lookup 5 s, dial 5 s).
type Options struct {
	JoinTimeout       time.Duration
	PeerLookupTimeout time.Duration
	DialTimeout       time.Duration
	// RetireDelay is how long a replaced node stays open for connections other
	// callers still hold (default 5 minutes).
	RetireDelay time.Duration
}

// Tailnet is a Dialer that joins lazily and reuses one node. It is safe for
// concurrent use.
type Tailnet struct {
	newNode NodeFactory
	opt     Options

	mu      sync.Mutex
	node    Node
	joining *join
}

var _ Dialer = (*Tailnet)(nil)

// New returns a Tailnet that builds its node with newNode on first use.
func New(newNode NodeFactory, opt Options) *Tailnet {
	if opt.JoinTimeout <= 0 {
		opt.JoinTimeout = defaultJoinTimeout
	}
	if opt.PeerLookupTimeout <= 0 {
		opt.PeerLookupTimeout = defaultPeerLookupTimeout
	}
	if opt.DialTimeout <= 0 {
		opt.DialTimeout = defaultDialTimeout
	}
	if opt.RetireDelay <= 0 {
		opt.RetireDelay = 5 * time.Minute
	}
	return &Tailnet{newNode: newNode, opt: opt}
}

// join is one in-flight join that every waiting caller shares.
type join struct {
	done chan struct{}
	node Node
	err  error
}

// ensure returns the joined node, joining if there is none. A failed join is
// not cached, so the next call tries again. The join runs on its own context
// (bounded by JoinTimeout), so callers wait on it without holding the lock and
// each returns as soon as its own ctx ends.
func (t *Tailnet) ensure(ctx context.Context) (Node, error) {
	t.mu.Lock()
	if t.node != nil {
		n := t.node
		t.mu.Unlock()
		return n, nil
	}
	j := t.joining
	if j == nil {
		j = &join{done: make(chan struct{})}
		t.joining = j
		go t.runJoin(j)
	}
	t.mu.Unlock()
	select {
	case <-j.done:
		if j.err != nil {
			return nil, j.err
		}
		return j.node, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("%w: gave up waiting to join the tailnet: %v", ErrTailnetUnavailable, ctx.Err())
	}
}

func (t *Tailnet) runJoin(j *join) {
	jctx, cancel := context.WithTimeout(context.Background(), t.opt.JoinTimeout)
	defer cancel()
	type res struct {
		n   Node
		err error
	}
	ch := make(chan res, 1)
	go func() {
		n, err := t.newNode(jctx)
		if err == nil {
			if err = n.Up(jctx); err != nil {
				_ = n.Close()
				n = nil
			}
		}
		ch <- res{n, err}
	}()
	var r res
	select {
	case r = <-ch:
	case <-jctx.Done():
		// The goroutine may still finish; close what it built so a late node
		// does not leak.
		go func() {
			if late := <-ch; late.n != nil {
				_ = late.n.Close()
			}
		}()
		r.err = fmt.Errorf("joining the tailnet took longer than %s", t.opt.JoinTimeout)
	}
	t.mu.Lock()
	if r.err != nil {
		j.err = fmt.Errorf("%w: join the tailnet: %v", ErrTailnetUnavailable, r.err)
	} else {
		j.node = r.n
		t.node = r.n
	}
	t.joining = nil
	t.mu.Unlock()
	close(j.done)
}

func (t *Tailnet) joined() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.node != nil
}

// retire forgets n (if it is still current) so the next call rejoins. It does
// not close n at once: connections other callers already hold ride on it. It
// closes after RetireDelay.
func (t *Tailnet) retire(n Node) {
	t.mu.Lock()
	if t.node == n {
		t.node = nil
	}
	t.mu.Unlock()
	time.AfterFunc(t.opt.RetireDelay, func() { _ = n.Close() })
}

// Dial connects to addr (host:port) through the tailnet. The host is a peer
// name looked up in the peer list. A failed dial on a reused node (not a
// cancelled caller) rejoins once and retries. The whole call stays inside
// RequestBudget.
func (t *Tailnet) Dial(ctx context.Context, network, addr string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, RequestBudget)
	defer cancel()
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("tailnetdial: bad address %q: %w", addr, err)
	}
	reused := t.joined()
	n, err := t.ensure(ctx)
	if err != nil {
		return nil, err
	}
	conn, err := t.dialOn(ctx, n, network, host, port)
	if err != nil && reused && ctx.Err() == nil {
		// The reused node may be stale (the container was frozen and thawed).
		t.retire(n)
		if n, err = t.ensure(ctx); err != nil {
			return nil, err
		}
		conn, err = t.dialOn(ctx, n, network, host, port)
	}
	return conn, err
}

func (t *Tailnet) dialOn(ctx context.Context, n Node, network, host, port string) (net.Conn, error) {
	pctx, pcancel := context.WithTimeout(ctx, t.opt.PeerLookupTimeout)
	ip, err := n.PeerAddr(pctx, host)
	pcancel()
	if err != nil {
		return nil, fmt.Errorf("%w: find gateway %q in the peer list: %v", ErrTailnetUnavailable, host, err)
	}
	dctx, dcancel := context.WithTimeout(ctx, t.opt.DialTimeout)
	defer dcancel()
	conn, err := n.Dial(dctx, network, net.JoinHostPort(ip, port))
	if err != nil {
		return nil, fmt.Errorf("%w: %s:%s did not answer (is the gateway host on?): %v", ErrGatewayUnreachable, host, port, err)
	}
	return conn, nil
}

// Close leaves the tailnet.
func (t *Tailnet) Close() error {
	t.mu.Lock()
	n := t.node
	t.node = nil
	t.mu.Unlock()
	if n == nil {
		return nil
	}
	return n.Close()
}

// MatchPeer reports whether a peer's host name or MagicDNS name equals host,
// ignoring case and a trailing dot.
func MatchPeer(host, hostName, dnsName string) bool {
	h := strings.TrimSuffix(strings.ToLower(host), ".")
	if h == "" {
		return false
	}
	if strings.ToLower(hostName) == h {
		return true
	}
	d := strings.TrimSuffix(strings.ToLower(dnsName), ".")
	return d == h || strings.HasPrefix(d, h+".")
}
