// Package gateway serves the public BotGate HTTP API (/v1/command, /v1/query, /healthz), /mcp, and Ops HTTP endpoints (/v1/ops/*).
package gateway

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/SongZihuan/hbots/hbots/internal/server/app"
	"github.com/SongZihuan/hbots/hbots/internal/server/mcp"
	"github.com/SongZihuan/hbots/hbots/internal/server/oauth"
)

var startApp = func(a *app.App, ctx context.Context) error {
	return a.Start(ctx)
}

// ServeOptions configures optional in-memory managers bound once the assembly starts.
type ServeOptions struct {
	Pair   *PairManager
	Grants *oauth.GrantManager
}

// ServeApp starts the six-subsystem assembly and publishes execution and Ops HTTP endpoints.
func ServeApp(ctx context.Context, cfg app.Config, pair ...*PairManager) error {
	var opts ServeOptions
	if len(pair) > 0 {
		opts.Pair = pair[0]
	}
	return ServeAppWithOptions(ctx, cfg, opts)
}

// ServeAppWithOptions starts the assembly with optional pair and OAuth grant managers.
func ServeAppWithOptions(ctx context.Context, cfg app.Config, opts ServeOptions) error {
	pm := NewPairManager()
	if opts.Pair != nil {
		pm = opts.Pair
	}
	verifier := oauth.NewAccessTokenVerifier(cfg.Server.HTTP.PublicURL)
	hosted, err := app.New(cfg, app.WithAuthFallback(verifier.Verify))
	if err != nil {
		return err
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	errCh := make(chan error, 3)
	go func() { errCh <- startApp(hosted, runCtx) }()
	if err := waitAppReady(runCtx, hosted, errCh); err != nil {
		cancel()
		_ = hosted.Stop(context.Background())
		if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			return nil
		}
		return err
	}
	clientStore, err := oauth.OpenClientStore(cfg.Auth.DBPath)
	if err != nil {
		cancel()
		_ = hosted.Stop(context.Background())
		return err
	}
	defer func() { _ = clientStore.Close() }()
	verifier.Bind(clientStore, hosted.Auth())
	defer verifier.Bind(nil, nil)
	pm.BindAuth(hosted.Auth())
	defer pm.BindAuth(nil)
	if opts.Grants != nil {
		opts.Grants.BindAuth(hosted.Auth())
		defer opts.Grants.BindAuth(nil)
	}
	opsAddr := strings.TrimSpace(cfg.Server.HTTP.OpsAddr)
	ops := newOpsHandler(hosted.Auth(), hosted.Secrets(), hosted.Gate(), cfg.Kernel.PipelinesDir, Version, cfg.Server.HTTP.Addr, opsAddr, time.Now().UTC(), hosted.Notify())
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	rest := newRESTHandler(hosted.Gate())
	mux.Handle("POST /v1/command", rest)
	mux.Handle("POST /v1/query", rest)
	oauth.RegisterMetadataRoutes(mux, cfg.Server.HTTP.PublicURL)
	oauth.RegisterRegistrationRoute(mux, clientStore)
	oauth.RegisterAuthorizeRoute(mux, clientStore, opts.Grants, cfg.Server.HTTP.PublicURL)
	oauth.RegisterTokenRoute(mux, clientStore, hosted.Auth(), cfg.Server.HTTP.PublicURL)
	oauth.RegisterRevokeRoute(mux, clientStore)
	mux.Handle("/mcp", mcp.New(hosted.Gate(), mcp.WithPublicURL(cfg.Server.HTTP.PublicURL)))
	if opsAddr == "" {
		mux.HandleFunc("POST /v1/ops/pair", pm.HandleOpsRedeem)
		mux.Handle("/v1/ops/", ops)
	}
	httpSrv := &http.Server{Addr: cfg.Server.HTTP.Addr, Handler: mux, ReadHeaderTimeout: cfg.Server.HTTP.ReadHeaderTimeout}
	ln, err := net.Listen("tcp", cfg.Server.HTTP.Addr)
	if err != nil {
		cancel()
		_ = hosted.Stop(context.Background())
		return err
	}
	servers, listeners := []*http.Server{httpSrv}, []net.Listener{ln}
	if opsAddr != "" {
		opsMux := http.NewServeMux()
		opsMux.HandleFunc("POST /v1/ops/pair", pm.HandleOpsRedeem)
		opsMux.Handle("/v1/ops/", ops)
		opsLn, opsErr := net.Listen("tcp", opsAddr)
		if opsErr != nil {
			_ = ln.Close()
			cancel()
			_ = hosted.Stop(context.Background())
			return opsErr
		}
		servers = append(servers, &http.Server{Addr: opsAddr, Handler: opsMux, ReadHeaderTimeout: cfg.Server.HTTP.ReadHeaderTimeout})
		listeners = append(listeners, opsLn)
	}
	for i := range servers {
		go func(s *http.Server, l net.Listener) {
			if serveErr := s.Serve(l); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
				errCh <- serveErr
			}
		}(servers[i], listeners[i])
	}
	select {
	case <-ctx.Done():
		shutdownCtx, stop := context.WithTimeout(context.Background(), cfg.Server.HTTP.ShutdownTimeout)
		defer stop()
		for _, srv := range servers {
			_ = srv.Shutdown(shutdownCtx)
		}
		verifier.Bind(nil, nil)
		_ = clientStore.Close()
		cancel()
		runErr, stopErr := <-errCh, hosted.Stop(context.Background())
		if runErr != nil && !errors.Is(runErr, context.Canceled) {
			return errors.Join(runErr, stopErr)
		}
		return stopErr
	case err := <-errCh:
		cancel()
		for _, srv := range servers {
			_ = srv.Close()
		}
		verifier.Bind(nil, nil)
		_ = clientStore.Close()
		_ = hosted.Stop(context.Background())
		return err
	}
}

func waitAppReady(ctx context.Context, hosted *app.App, errCh <-chan error) error {
	ready := hosted.Ready()
	if ready == nil {
		return fmt.Errorf("assembly kernel is not initialized")
	}
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case err := <-errCh:
		if err != nil {
			return err
		}
		return fmt.Errorf("assembly kernel stopped during startup")
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return fmt.Errorf("assembly kernel start timeout")
	case <-ready:
	}
	select {
	case err := <-errCh:
		if err != nil {
			return err
		}
		return fmt.Errorf("assembly kernel stopped during startup")
	default:
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !hosted.Running() || hosted.Gate() == nil {
		return fmt.Errorf("assembly kernel stopped during startup")
	}
	return nil
}
