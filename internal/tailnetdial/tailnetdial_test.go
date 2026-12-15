package tailnetdial

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"
)

type fakeNode struct {
	upErr   error
	upBlock atomic.Bool
	peerErr error
	dialErr error
	closed  atomic.Int32
	dials   atomic.Int32
	addr    atomic.Value
}

func (n *fakeNode) Up(ctx context.Context) error {
	if n.upBlock.Load() {
		<-ctx.Done()
		return ctx.Err()
	}
	return n.upErr
}
func (n *fakeNode) PeerAddr(ctx context.Context, host string) (string, error) {
	if n.peerErr != nil {
		return "", n.peerErr
	}
	return "100.64.0.9", nil
}
func (n *fakeNode) Dial(ctx context.Context, network, addr string) (net.Conn, error) {
	n.dials.Add(1)
	n.addr.Store(addr)
	if n.dialErr != nil {
		return nil, n.dialErr
	}
	c, _ := net.Pipe()
	return c, nil
}
func (n *fakeNode) Close() error { n.closed.Add(1); return nil }

func factory(nodes ...*fakeNode) (NodeFactory, *atomic.Int32) {
	var built atomic.Int32
	return func(ctx context.Context) (Node, error) {
		i := int(built.Add(1)) - 1
		if i >= len(nodes) {
			i = len(nodes) - 1
		}
		return nodes[i], nil
	}, &built
}

func TestTailnetNodeReusedAcrossCalls(t *testing.T) {
	n := &fakeNode{}
	f, built := factory(n)
	d := New(f, Options{})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := d.Dial(context.Background(), "tcp", "gw:1143")
			if err != nil {
				t.Error(err)
				return
			}
			c.Close()
		}()
	}
	wg.Wait()
	if built.Load() != 1 {
		t.Fatalf("built %d nodes for 8 concurrent calls, want 1", built.Load())
	}
	if got := n.addr.Load(); got != "100.64.0.9:1143" {
		t.Fatalf("dialed %v, want the peer IP and the requested port", got)
	}
}

func TestTailnetJoinTimeout(t *testing.T) {
	n := blockedNode()
	f, _ := factory(n)
	d := New(f, Options{JoinTimeout: 50 * time.Millisecond})
	start := time.Now()
	_, err := d.Dial(context.Background(), "tcp", "gw:1143")
	if !errors.Is(err, ErrTailnetUnavailable) {
		t.Fatalf("err = %v, want tailnet_unavailable", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("join did not stop at its timeout: %s", time.Since(start))
	}
	// A failed join is not cached: the next call tries again.
	n.upBlock.Store(false)
	if c, err := d.Dial(context.Background(), "tcp", "gw:1143"); err != nil {
		t.Fatalf("retry after a failed join: %v", err)
	} else {
		c.Close()
	}
}

func TestTailnetUnavailableErrorIsClear(t *testing.T) {
	// Join fails.
	f, _ := factory(&fakeNode{upErr: errors.New("control plane down")})
	_, err := New(f, Options{}).Dial(context.Background(), "tcp", "gw:1143")
	if !errors.Is(err, ErrTailnetUnavailable) || !strings.Contains(err.Error(), "tailnet_unavailable") {
		t.Fatalf("join failure = %v", err)
	}
	// Gateway missing from the peer list.
	f, _ = factory(&fakeNode{peerErr: errors.New("no peer")})
	_, err = New(f, Options{}).Dial(context.Background(), "tcp", "gw:1143")
	if !errors.Is(err, ErrTailnetUnavailable) {
		t.Fatalf("missing peer = %v", err)
	}
	// Peer found, Mini off: a different, equally clear error.
	f, _ = factory(&fakeNode{dialErr: errors.New("i/o timeout")})
	_, err = New(f, Options{}).Dial(context.Background(), "tcp", "gw:1143")
	if !errors.Is(err, ErrGatewayUnreachable) || errors.Is(err, ErrTailnetUnavailable) || !strings.Contains(err.Error(), "proton_gateway_unreachable") {
		t.Fatalf("offline gateway = %v", err)
	}
	// A bad address is refused before any join.
	f, built := factory(&fakeNode{})
	if _, err = New(f, Options{}).Dial(context.Background(), "tcp", "nohostport"); err == nil || built.Load() != 0 {
		t.Fatalf("bad address: err=%v built=%d", err, built.Load())
	}
}

func TestTailnetRejoinsOnceWhenReusedNodeFails(t *testing.T) {
	stale := &fakeNode{dialErr: errors.New("stale")}
	fresh := &fakeNode{}
	f, built := factory(stale, fresh)
	d := New(f, Options{RetireDelay: 50 * time.Millisecond})
	if _, err := d.Dial(context.Background(), "tcp", "gw:1143"); !errors.Is(err, ErrGatewayUnreachable) {
		t.Fatalf("first dial on a new node should not retry: %v", err)
	}
	// stale is now cached; a failure on this reused node rejoins once.
	c, err := d.Dial(context.Background(), "tcp", "gw:1143")
	if err != nil {
		t.Fatalf("rejoin: %v", err)
	}
	c.Close()
	if built.Load() != 2 {
		t.Fatalf("built=%d, want a second node", built.Load())
	}
	if stale.closed.Load() != 0 {
		t.Fatal("the replaced node was closed at once, which would cut connections other callers hold")
	}
	deadline := time.Now().Add(2 * time.Second)
	for stale.closed.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if stale.closed.Load() == 0 {
		t.Fatal("the replaced node was never closed")
	}
	if err := d.Close(); err != nil || fresh.closed.Load() != 1 {
		t.Fatalf("close: %v closed=%d", err, fresh.closed.Load())
	}
}

func TestMatchPeer(t *testing.T) {
	cases := []struct {
		host, hn, dns string
		want          bool
	}{
		{"gw", "gw", "", true},
		{"GW", "gw", "", true},
		{"gw", "other", "gw.tail1234.ts.net.", true},
		{"gw.tail1234.ts.net", "x", "gw.tail1234.ts.net.", true},
		{"gw", "gw2", "gw2.tail1234.ts.net.", false},
		{"", "", "", false},
	}
	for _, c := range cases {
		if got := MatchPeer(c.host, c.hn, c.dns); got != c.want {
			t.Errorf("MatchPeer(%q,%q,%q) = %v", c.host, c.hn, c.dns, got)
		}
	}
}

type fakeSSM struct {
	vals  map[string]string
	calls atomic.Int32
}

func (f *fakeSSM) GetParameter(ctx context.Context, in *ssm.GetParameterInput, _ ...func(*ssm.Options)) (*ssm.GetParameterOutput, error) {
	f.calls.Add(1)
	if in.WithDecryption == nil || !*in.WithDecryption {
		return nil, errors.New("must decrypt")
	}
	v, ok := f.vals[*in.Name]
	if !ok {
		return nil, errors.New("ParameterNotFound")
	}
	return &ssm.GetParameterOutput{Parameter: &ssmtypes.Parameter{Value: aws.String(v)}}, nil
}

func TestSSMCredentialsReadOnceAndNamedPathsOnly(t *testing.T) {
	f := &fakeSSM{vals: map[string]string{"/p/id": "i", "/p/secret": "s"}}
	cr := SSMCredentials(f, "/p/id", "/p/secret")
	for i := 0; i < 3; i++ {
		id, sec, err := cr(context.Background())
		if err != nil || id != "i" || sec != "s" {
			t.Fatalf("creds = %q %q %v", id, sec, err)
		}
	}
	if f.calls.Load() != 2 {
		t.Fatalf("ssm calls = %d, want 2 (cached after the first read)", f.calls.Load())
	}
	if _, _, err := SSMCredentials(f, "/p/id", "/missing")(context.Background()); err == nil {
		t.Fatal("missing parameter did not fail")
	}
}

// TestTailnetCallerCancelDuringSharedJoin: a caller whose own context ends
// returns at once even while another caller's join is still running.
func TestTailnetCallerCancelDuringSharedJoin(t *testing.T) {
	n := blockedNode()
	f, _ := factory(n)
	d := New(f, Options{JoinTimeout: 5 * time.Second})
	go d.Dial(context.Background(), "tcp", "gw:1143") // starts the join
	time.Sleep(50 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := d.Dial(ctx, "tcp", "gw:1143")
	if !errors.Is(err, ErrTailnetUnavailable) || time.Since(start) > time.Second {
		t.Fatalf("err=%v after %s, want a prompt tailnet_unavailable", err, time.Since(start))
	}
}

// TestTailnetFailedDialDoesNotCloseSharedNode: a cancelled caller never
// retires the shared node, and a failed dial does not close it at once.
func TestTailnetFailedDialDoesNotCloseSharedNode(t *testing.T) {
	n := &fakeNode{}
	f, _ := factory(n)
	d := New(f, Options{RetireDelay: time.Hour})
	c, err := d.Dial(context.Background(), "tcp", "gw:1143")
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	n.dialErr = errors.New("smtp port closed")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := d.Dial(ctx, "tcp", "gw:1025"); err == nil {
		t.Fatal("cancelled dial succeeded")
	}
	if n.closed.Load() != 0 || !d.joined() {
		t.Fatal("a cancelled caller retired the shared node")
	}
	if _, err := d.Dial(context.Background(), "tcp", "gw:1025"); err == nil {
		t.Fatal("failing dial succeeded")
	}
	if n.closed.Load() != 0 {
		t.Fatal("a failed dial closed the node at once")
	}
}

func blockedNode() *fakeNode {
	n := &fakeNode{}
	n.upBlock.Store(true)
	return n
}
