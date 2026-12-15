// Command moose-gateway runs on the Mac Mini beside Proton Mail Bridge. It
// joins the tailnet with tsnet and forwards TCP 1143 (IMAP) and 1025 (SMTP)
// to Bridge for peers tagged tag:moose-lambda, and nothing else.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"tailscale.com/client/local"
	"tailscale.com/tsnet"

	"github.com/change-fabric/moose/internal/auth"
	"github.com/change-fabric/moose/internal/gateway"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	showVersion := flag.Bool("version", false, "print version and exit")
	health := flag.Bool("healthcheck", false, "query the local status endpoint and exit 0 when it answers")
	flag.Parse()
	if *showVersion {
		fmt.Println("moose-gateway", version)
		return
	}
	cfg, err := gateway.LoadConfig(os.Getenv, gateway.ReadFile)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if *health {
		if err := healthcheck(cfg.StatusAddr); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if err := run(log, cfg); err != nil {
		log.Error("moose-gateway exiting", "err", err)
		os.Exit(1)
	}
}

func healthcheck(addr string) error {
	c := http.Client{Timeout: 6 * time.Second}
	resp, err := c.Get("http://" + addr + "/healthz")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var st gateway.Status
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		return err
	}
	return nil
}

func run(log *slog.Logger, cfg gateway.Config) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	ts := &tsnet.Server{
		Hostname:      cfg.Hostname,
		Dir:           cfg.StateDir,
		AuthKey:       cfg.AuthKey,
		AdvertiseTags: []string{"tag:proton-bridge"},
		Logf:          func(string, ...any) {},
	}
	defer ts.Close()
	if _, err := ts.Up(ctx); err != nil {
		return fmt.Errorf("tsnet up (if the auth key expired or was reused, issue a new one): %w", err)
	}
	lc, err := ts.LocalClient()
	if err != nil {
		return fmt.Errorf("tsnet local client: %w", err)
	}
	opts := cfg.Options
	opts.Log = log
	opts.WhoIs = whoIs{lc}
	opts.Listen = ts.Listen
	g, err := gateway.New(opts)
	if err != nil {
		return err
	}
	srv := &http.Server{Addr: cfg.StatusAddr, Handler: g.StatusHandler(), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("status server", "err", err)
		}
	}()
	defer srv.Close()
	log.Info("moose-gateway serving", "version", version, "host", cfg.Hostname, "allowed_tag", cfg.AllowedTag)
	return g.Serve(ctx)
}

// whoIs adapts the tsnet LocalClient to auth.WhoIser.
type whoIs struct{ lc *local.Client }

func (w whoIs) WhoIs(ctx context.Context, addr string) (auth.Identity, error) {
	res, err := w.lc.WhoIs(ctx, addr)
	if err != nil {
		return auth.Identity{}, err
	}
	if res.Node == nil {
		return auth.Identity{}, auth.ErrNoIdentity
	}
	id := auth.Identity{Node: res.Node.ComputedName}
	if res.Node.IsTagged() {
		id.Tags = append([]string(nil), res.Node.Tags...)
		return id, nil
	}
	if res.UserProfile == nil {
		return auth.Identity{}, auth.ErrNoIdentity
	}
	id.Login = res.UserProfile.LoginName
	return id, nil
}
