// Package gateway is the Mac Mini side of the Proton path. It sits beside
// Proton Mail Bridge, accepts connections only from the one allowed tailnet
// tag on the two Bridge ports, and forwards the bytes to Bridge. It never
// parses, stores or logs what passes through, and it holds no credentials.
package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/change-fabric/moose/internal/auth"
)

// Tailnet-facing ports. The gateway listens on these and on nothing else.
const (
	ListenIMAP = 1143
	ListenSMTP = 1025
)

// Options configures a Gateway. Zero values take safe defaults.
type Options struct {
	UpstreamHost string // Bridge host, default host.docker.internal
	IMAPPort     int    // Bridge IMAP port, default 1143
	SMTPPort     int    // Bridge SMTP port, default 1025
	AllowedTag   string // required peer tag, default tag:moose-lambda
	MaxIMAP      int    // concurrent upstream IMAP connections, default 3
	MaxSMTP      int    // concurrent upstream SMTP connections, default 2
	Idle         time.Duration
	Total        time.Duration
	Dial         time.Duration
	Banner       time.Duration

	Log    *slog.Logger
	WhoIs  auth.WhoIser
	Listen func(network, addr string) (net.Listener, error) // tsnet seam
}

type service struct {
	name     string // "imap" or "smtp"
	listen   int
	upstream int
	sem      chan struct{}
	active   atomic.Int64
	refused  atomic.Int64
}

// Gateway forwards the two Bridge ports for allowed peers.
type Gateway struct {
	o       Options
	imap    *service
	smtp    *service
	deniedN atomic.Int64
}

// New applies defaults and builds a Gateway.
func New(o Options) (*Gateway, error) {
	if o.WhoIs == nil || o.Listen == nil {
		return nil, errors.New("gateway: WhoIs and Listen are required")
	}
	if o.UpstreamHost == "" {
		o.UpstreamHost = "host.docker.internal"
	}
	o.IMAPPort = def(o.IMAPPort, 1143)
	o.SMTPPort = def(o.SMTPPort, 1025)
	o.MaxIMAP = def(o.MaxIMAP, 3)
	o.MaxSMTP = def(o.MaxSMTP, 2)
	if o.AllowedTag == "" {
		o.AllowedTag = "tag:moose-lambda"
	}
	o.Idle = defD(o.Idle, 5*time.Minute)
	o.Total = defD(o.Total, 30*time.Minute)
	o.Dial = defD(o.Dial, 5*time.Second)
	o.Banner = defD(o.Banner, 5*time.Second)
	if o.Log == nil {
		o.Log = slog.New(slog.NewJSONHandler(io.Discard, nil))
	}
	return &Gateway{
		o:    o,
		imap: &service{name: "imap", listen: ListenIMAP, upstream: o.IMAPPort, sem: make(chan struct{}, o.MaxIMAP)},
		smtp: &service{name: "smtp", listen: ListenSMTP, upstream: o.SMTPPort, sem: make(chan struct{}, o.MaxSMTP)},
	}, nil
}

func def(v, d int) int {
	if v <= 0 {
		return d
	}
	return v
}

func defD(v, d time.Duration) time.Duration {
	if v <= 0 {
		return d
	}
	return v
}

// Serve listens on the two Bridge ports and blocks until ctx ends.
func (g *Gateway) Serve(ctx context.Context) error {
	var wg sync.WaitGroup
	var lns []net.Listener
	for _, s := range []*service{g.imap, g.smtp} {
		ln, err := g.o.Listen("tcp", ":"+strconv.Itoa(s.listen))
		if err != nil {
			for _, l := range lns {
				l.Close()
			}
			return fmt.Errorf("gateway: listen %d: %w", s.listen, err)
		}
		lns = append(lns, ln)
		wg.Add(1)
		go func() {
			defer wg.Done()
			g.accept(ctx, ln, s)
		}()
	}
	<-ctx.Done()
	for _, l := range lns {
		l.Close()
	}
	wg.Wait()
	return nil
}

func (g *Gateway) accept(ctx context.Context, ln net.Listener, s *service) {
	var conns sync.WaitGroup
	defer conns.Wait()
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() == nil {
				g.o.Log.Error("accept failed", "service", s.name, "err", err)
			}
			return
		}
		conns.Add(1)
		go func() {
			defer conns.Done()
			g.handle(ctx, c, s)
		}()
	}
}

func (g *Gateway) handle(ctx context.Context, c net.Conn, s *service) {
	defer c.Close()
	wctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	id, err := g.o.WhoIs.WhoIs(wctx, c.RemoteAddr().String())
	cancel()
	if err != nil {
		g.deny(s, auth.Identity{}, "identity unavailable")
		return
	}
	if !slices.Contains(id.Tags, g.o.AllowedTag) {
		g.deny(s, id, "peer lacks allowed tag")
		return
	}
	select {
	case s.sem <- struct{}{}:
	default:
		s.refused.Add(1)
		g.o.Log.Warn("connection refused", "service", s.name, "reason", "busy", "node", id.Node, "max", cap(s.sem))
		g.bye(c, s, fmt.Sprintf("busy: %d %s connections already open, retry shortly", cap(s.sem), s.name))
		return
	}
	s.active.Add(1)
	defer func() { s.active.Add(-1); <-s.sem }()

	up, banner, state := g.dialBanner(ctx, s)
	if state != stateOK {
		s.refused.Add(1)
		g.o.Log.Warn("connection refused", "service", s.name, "reason", string(state), "node", id.Node)
		g.bye(c, s, state.message())
		return
	}
	defer up.Close()
	if _, err := c.Write(banner); err != nil {
		return
	}
	start := time.Now()
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done(): // shutdown: cut live connections instead of waiting out the timeouts
			c.Close()
			up.Close()
		case <-done:
		}
	}()
	reason := pipe(c, up, g.o.Idle, g.o.Total)
	g.o.Log.Info("connection closed", "service", s.name, "node", id.Node, "reason", reason, "duration_ms", time.Since(start).Milliseconds())
}

func (g *Gateway) deny(s *service, id auth.Identity, why string) {
	g.deniedN.Add(1)
	g.o.Log.Warn("peer refused", "service", s.name, "reason", why, "node", id.Node, "login", id.Login, "tags", id.Tags)
}

// bye writes a protocol-shaped refusal so clients show the text.
func (g *Gateway) bye(c net.Conn, s *service, msg string) {
	_ = c.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if s.name == "imap" {
		fmt.Fprintf(c, "* BYE moose-gateway: %s\r\n", msg)
		return
	}
	fmt.Fprintf(c, "421 4.3.2 moose-gateway: %s\r\n", msg)
}

// pipe copies both ways until either side ends, goes idle or hits the total
// cap. It returns why it stopped and never looks at the bytes.
func pipe(a, b net.Conn, idle, total time.Duration) string {
	deadline := time.Now().Add(total)
	reasons := make(chan string, 2)
	var last atomic.Int64 // unix nanos of the latest transfer in either direction
	last.Store(time.Now().UnixNano())
	run := func(dst, src net.Conn) {
		buf := make([]byte, 32*1024)
		for {
			d := time.Now().Add(idle)
			if d.After(deadline) {
				d = deadline
			}
			_ = src.SetReadDeadline(d)
			n, err := src.Read(buf)
			if n > 0 {
				last.Store(time.Now().UnixNano())
				wd := time.Now().Add(idle) // fresh data: restart the write window
				if wd.After(deadline) {
					wd = deadline
				}
				_ = dst.SetWriteDeadline(wd)
				if _, werr := dst.Write(buf[:n]); werr != nil {
					reasons <- "write error"
					return
				}
			}
			if err != nil {
				if errors.Is(err, os.ErrDeadlineExceeded) && time.Now().Before(deadline) &&
					time.Since(time.Unix(0, last.Load())) < idle {
					continue // the other direction is still moving data
				}
				switch {
				case errors.Is(err, os.ErrDeadlineExceeded) && !time.Now().Before(deadline):
					reasons <- "total timeout"
				case errors.Is(err, os.ErrDeadlineExceeded):
					reasons <- "idle timeout"
				default:
					reasons <- "closed"
				}
				return
			}
		}
	}
	go run(b, a)
	go run(a, b)
	r := <-reasons
	a.Close()
	b.Close()
	<-reasons
	return r
}
