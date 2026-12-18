// Command moose-email is the moose email MCP server. It runs as an AWS Lambda
// behind an API Gateway HTTP API when AWS_LAMBDA_RUNTIME_API is set, and as a
// plain HTTP server on MOOSE_LISTEN otherwise (local development).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"github.com/change-fabric/moose/internal/accounts/accountspage"
	"github.com/change-fabric/moose/internal/secheaders"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/aws/aws-lambda-go/lambda"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/change-fabric/moose/internal/accounts/connect"
	"github.com/change-fabric/moose/internal/config"
	"github.com/change-fabric/moose/internal/email/tools"
	"github.com/change-fabric/moose/internal/mcpkit"
	"github.com/change-fabric/moose/internal/oauthas"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const (
	serverName      = "moose-email"
	shutdownTimeout = 15 * time.Second
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "kill-switch" {
		if err := runKillSwitch(context.Background(), os.Args[2:], os.Stdout, defaultAWS); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "sweep-sends" {
		if err := runSweepSends(context.Background(), os.Stdout, defaultAWS); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println(serverName, version)
		return
	}
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if err := run(log); err != nil {
		log.Error(serverName+" exiting", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	if err := cfg.ValidateEmail(); err != nil {
		return err
	}
	w, err := buildConnect(context.Background(), cfg, log, defaultAWS)
	if err != nil {
		return err
	}
	var (
		mounts   []mount
		protect  func(http.Handler) http.Handler
		register func(*sdk.Server)
	)
	if w != nil {
		defer w.store.Close()
		mounts = append(mounts, mount{connect.Prefix, w.connect.Handler()})
		mounts = append(mounts, assetMounts(w)...)
		if w.oauth != nil {
			mounts = append(mounts, oauthMounts(w.oauth)...)
			protect = w.oauth.Protect
		}
		register = registerTools(w, cfg)
	}
	h := newHandlerAuth(version, protect, register, mounts...)
	if w != nil && w.guard != nil {
		// Every request, on any route, first retries an unfinished sign-out.
		h = w.guard.Middleware(h)
	}
	if os.Getenv("AWS_LAMBDA_RUNTIME_API") != "" {
		lambda.Start(lambdaHandler(h, scheduledSender(w), executor(w), log, os.Stdout))
		return nil
	}
	if cfg.Listen == "" {
		return errors.New("set MOOSE_LISTEN to serve outside Lambda")
	}
	return serve(log, cfg.Listen, h)
}

// assetMounts serves the built workspace's /assets from this process.
func assetMounts(w *wiring) []mount {
	if w.bundle == nil {
		return nil
	}
	am := http.NewServeMux()
	am.Handle("GET /assets/{name}", w.bundle.Assets())
	return []mount{{"/assets/", am}}
}

// registerTools adds the email tools. Without the OAuth server (local
// development) a request has no token, so the dev identity stands in as owner.
func registerTools(w *wiring, cfg config.Config) func(*sdk.Server) {
	d := toolDeps(w, cfg)
	return func(s *sdk.Server) { tools.Register(s, d) }
}

// toolDeps builds the tool dependencies from the wiring and config.
func toolDeps(w *wiring, cfg config.Config) tools.Deps {
	d := tools.Deps{Store: w.tools, Providers: w.providers, Attach: w.attach, Send: w.send, CursorKey: w.cursorKey}
	if cfg.Email != nil {
		d.AccountsURL = accountspage.URL(cfg.Email.BaseURL)
	}
	if w.oauth == nil && cfg.Env == config.EnvDev {
		d.FallbackOwner = cfg.DevIdentity
	}
	return d
}

// oauthMounts routes the authorization server's paths to it. They match the
// API Gateway route map: /.well-known/*, /register, /authorize, /authorize/poll,
// /authorize/continue and /token, plus the dashboard login, its poll and its
// continue page under /connect/login.
func oauthMounts(as *oauthas.Server) []mount {
	h := as.Handler()
	var ms []mount
	for _, p := range []string{"/.well-known/", oauthas.RegisterPath, oauthas.AuthorizePath, oauthas.AuthorizePath + "/", oauthas.TokenPath, oauthas.LoginPath, oauthas.LoginPollPath, oauthas.LoginContinuePath} {
		ms = append(ms, mount{p, h})
	}
	return ms
}

// newHandler serves /healthz, the MCP endpoint and any extra mounts (the Google
// connect page), with /mcp open. It is the local development shape; a deployment
// that runs the OAuth server goes through newHandlerAuth.
func newHandler(version string, mounts ...mount) http.Handler {
	return newHandlerAuth(version, nil, nil, mounts...)
}

// newHandlerAuth is newHandler with protect wrapped around /mcp, which is
// auth.RequireBearerToken when the OAuth server is configured. register adds the
// tools; it is nil for a bare MCP endpoint.
func newHandlerAuth(version string, protect func(http.Handler) http.Handler, register func(*sdk.Server), mounts ...mount) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	// The bare domain is what people type; send them to the accounts page
	// instead of a raw API Gateway 404.
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, connect.PagePath, http.StatusFound)
	})
	var opts *sdk.ServerOptions
	if register != nil {
		opts = tools.ServerOptions()
	}
	srv := mcpkit.NewServer(serverName, version, opts)
	if register != nil {
		register(srv)
	}
	var mcp http.Handler = mcpkit.Handler(srv)
	if protect != nil {
		mcp = protect(mcp)
	}
	mux.Handle(oauthas.MCPPath, mcp)
	for _, m := range mounts {
		mux.Handle(m.pattern, m.handler)
		if m.pattern == connect.Prefix {
			// The accounts page is /connect itself, which Prefix does not match.
			mux.Handle(connect.PagePath, m.handler)
		}
	}
	return secheaders.HSTS(mux)
}

func serve(log *slog.Logger, addr string, h http.Handler) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	log.Info(serverName+" serving", "version", version, "addr", ln.Addr().String())
	select {
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
		sctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		if err := srv.Shutdown(sctx); err != nil {
			return fmt.Errorf("shutdown: %w", err)
		}
	}
	return nil
}
