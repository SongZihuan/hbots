// Package gateway serves the public BotGate HTTP API (/v1/command, /v1/query, /healthz), /mcp, inbound hooks (/v1/hooks/*), and Ops HTTP endpoints (/v1/ops/*).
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
	"github.com/SongZihuan/hbots/hbots/internal/server/inbound"
	"github.com/SongZihuan/hbots/hbots/internal/server/mcp"
	"github.com/SongZihuan/hbots/hbots/internal/server/oauth"
)

var startApp = func(a *app.App, ctx context.Context) error {
	return a.Start(ctx)
}

// ServeOptions configures optional in-memory managers bound once the assembly starts.
type ServeOptions struct {
	Pair *PairManager
}

// ServeApp starts the six-subsystem assembly and publishes execution and Ops HTTP endpoints.
func ServeApp(ctx context.Context, cfg app.Config, pair ...*PairManager) error {
	var opts ServeOptions
	if len(pair) > 0 {
		opts.Pair = pair[0]
	}
	return ServeAppWithOptions(ctx, cfg, opts)
}

// ServeAppWithOptions starts the assembly with an optional pairing manager.
func ServeAppWithOptions(ctx context.Context, cfg app.Config, opts ServeOptions) error {
	pm := NewPairManager()
	if opts.Pair != nil {
		pm = opts.Pair
	}
	hosted, err := app.New(cfg)
	if err != nil {
		return err
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	hook, hookStore, err := openInbound(cfg, hosted)
	if err != nil {
		_ = hosted.Stop(context.Background())
		return err
	}
	defer func() { closeInbound(hook, hookStore) }()
	errCh := make(chan error, 4)
	go func() { errCh <- startApp(hosted, runCtx) }()
	if err := waitAppReady(runCtx, hosted, errCh); err != nil {
		cancel()
		_ = hosted.Stop(context.Background())
		if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			return nil
		}
		return err
	}
	pm.BindAuth(hosted.Auth())
	defer pm.BindAuth(nil)
	opsAddr := strings.TrimSpace(cfg.Server.HTTP.OpsAddr)
	ops := newOpsHandler(hosted.Auth(), hosted.Secrets(), hosted.Gate(), cfg.Kernel.PipelinesDir, Version, cfg.Server.HTTP.Addr, opsAddr, time.Now().UTC(), hosted.Notify())
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	rest := newRESTHandler(hosted.Gate(), hosted.Auth(), cfg.Server.HTTP.PublicURL)
	mux.Handle("POST /v1/command", rest)
	mux.Handle("POST /v1/query", rest)
	resolver := oauth.NewClientResolver(hosted.Auth())
	oauth.RegisterMetadataRoutes(mux, cfg.Server.HTTP.PublicURL)
	oauth.RegisterRegistrationRoute(mux, hosted.Auth())
	oauth.RegisterAuthorizeRoute(mux, hosted.Auth(), resolver, cfg.Server.HTTP.PublicURL)
	oauth.RegisterTokenRoute(mux, hosted.Auth(), cfg.Server.HTTP.PublicURL)
	oauth.RegisterRevokeRoute(mux, hosted.Auth())
	mux.Handle("/mcp", mcp.New(hosted.Gate(), mcp.WithPublicURL(cfg.Server.HTTP.PublicURL), mcp.WithTokenExchanger(hosted.Auth())))
	if opsAddr == "" {
		mux.HandleFunc("POST /v1/ops/pair", pm.HandleOpsRedeem)
		mux.Handle("/v1/ops/", ops)
	}
	inboundAddr := strings.TrimSpace(cfg.Server.HTTP.InboundAddr)
	if hook != nil && inboundAddr == "" {
		mux.Handle("/v1/hooks/", hook)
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
	if hook != nil && inboundAddr != "" {
		hookMux := http.NewServeMux()
		hookMux.Handle("/v1/hooks/", hook)
		hookLn, hookErr := net.Listen("tcp", inboundAddr)
		if hookErr != nil {
			for _, l := range listeners {
				_ = l.Close()
			}
			cancel()
			_ = hosted.Stop(context.Background())
			return hookErr
		}
		servers = append(servers, &http.Server{Addr: inboundAddr, Handler: hookMux, ReadHeaderTimeout: cfg.Server.HTTP.ReadHeaderTimeout, ReadTimeout: cfg.Server.HTTP.ReadHeaderTimeout + cfg.Server.HTTP.ShutdownTimeout})
		listeners = append(listeners, hookLn)
	}
	if hook != nil {
		hook.Replay()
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
			_ = srv.Close()
		}
		cancel()
		closeInbound(hook, hookStore)
		runErr, stopErr := <-errCh, hosted.Stop(context.Background())
		if runErr != nil && !errors.Is(runErr, context.Canceled) {
			return errors.Join(runErr, stopErr)
		}
		return stopErr
	case err := <-errCh:
		shutdownCtx, stop := context.WithTimeout(context.Background(), cfg.Server.HTTP.ShutdownTimeout)
		defer stop()
		for _, srv := range servers {
			_ = srv.Shutdown(shutdownCtx)
			_ = srv.Close()
		}
		cancel()
		closeInbound(hook, hookStore)
		_ = hosted.Stop(context.Background())
		return err
	}
}

func openInbound(cfg app.Config, hosted *app.App) (*inbound.Handler, *inbound.Store, error) {
	if len(cfg.Inbound.Endpoints) == 0 {
		return nil, nil, nil
	}
	store, err := inbound.Open(cfg.Inbound.DBPath)
	if err != nil {
		return nil, nil, err
	}
	eps := make([]inbound.Endpoint, len(cfg.Inbound.Endpoints))
	for i, ep := range cfg.Inbound.Endpoints {
		eps[i] = inbound.Endpoint{Name: strings.TrimSpace(ep.Name), SecretHeader: strings.TrimSpace(ep.SecretHeader), SecretName: strings.TrimSpace(ep.SecretName), DedupPath: strings.TrimSpace(ep.DedupPath), Pipeline: strings.TrimSpace(ep.Pipeline)}
	}
	h := inbound.NewHandler(store, eps, hosted.Secrets().Resolver(), hosted.Gate(), cfg.Inbound.MaxBodyBytes)
	return h, store, nil
}

func closeInbound(h *inbound.Handler, store *inbound.Store) {
	if h != nil {
		h.Close()
	}
	if store != nil {
		_ = store.Close()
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
