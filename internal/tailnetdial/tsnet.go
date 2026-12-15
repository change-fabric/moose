package tailnetdial

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"path/filepath"

	"tailscale.com/tsnet"
)

// Tag is the tailnet tag the Lambda node advertises; the tailnet policy lets
// it reach the gateway ports only.
const Tag = "tag:moose-lambda"

// Credentials returns the OAuth client id and secret. The Lambda reads them
// from SSM Parameter Store once per cold start; they are never in the
// environment.
type Credentials func(ctx context.Context) (id, secret string, err error)

// NewTSNetFactory returns a NodeFactory for a real tsnet node: ephemeral,
// tagged, state under a fresh directory in the temp dir (HOME is not writable
// in Lambda).
func NewTSNetFactory(creds Credentials) NodeFactory {
	return func(ctx context.Context) (Node, error) {
		id, secret, err := creds(ctx)
		if err != nil {
			return nil, fmt.Errorf("read tailnet credentials: %w", err)
		}
		if id == "" || secret == "" {
			return nil, fmt.Errorf("tailnet credentials are empty")
		}
		var rnd [6]byte
		if _, err := rand.Read(rnd[:]); err != nil {
			return nil, err
		}
		suffix := hex.EncodeToString(rnd[:])
		dir := filepath.Join(os.TempDir(), "tsnet-"+suffix)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		return &tsnetNode{dir: dir, srv: &tsnet.Server{
			Dir:      dir,
			Hostname: "moose-email-" + suffix,
			// An OAuth secret mints an auth key only with tags; the suffix makes
			// the key ephemeral and pre-authorized.
			AuthKey:       secret + "?ephemeral=true&preauthorized=true",
			Ephemeral:     true,
			AdvertiseTags: []string{Tag},
			Logf:          func(string, ...any) {},
		}}, nil
	}
}

type tsnetNode struct {
	srv *tsnet.Server
	dir string
}

func (n *tsnetNode) Up(ctx context.Context) error {
	_, err := n.srv.Up(ctx)
	return err
}

func (n *tsnetNode) PeerAddr(ctx context.Context, host string) (string, error) {
	lc, err := n.srv.LocalClient()
	if err != nil {
		return "", err
	}
	st, err := lc.Status(ctx)
	if err != nil {
		return "", err
	}
	for _, p := range st.Peer {
		if !MatchPeer(host, p.HostName, p.DNSName) || len(p.TailscaleIPs) == 0 {
			continue
		}
		return p.TailscaleIPs[0].String(), nil
	}
	return "", fmt.Errorf("no peer named %q", host)
}

func (n *tsnetNode) Dial(ctx context.Context, network, addr string) (net.Conn, error) {
	return n.srv.Dial(ctx, network, addr)
}

func (n *tsnetNode) Close() error {
	err := n.srv.Close()
	_ = os.RemoveAll(n.dir)
	return err
}
