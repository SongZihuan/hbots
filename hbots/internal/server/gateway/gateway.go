// Package gateway serves the public BotGate HTTP API (/v1/command, /v1/query, /healthz) together with /mcp.
package gateway

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/SongZihuan/hbots/hbots/internal/server/app"
	"github.com/SongZihuan/hbots/hbots/internal/server/mcp"
)

var startApp = func(a *app.App, ctx context.Context) error {
	return a.Start(ctx)
}

// ServeApp starts the six-subsystem assembly and publishes /healthz, /v1/command, /v1/query, /v1/ops/pair, and /mcp.
func ServeApp(ctx context.Context, cfg app.Config, pair ...*PairManager) error {
	pm := NewPairManager()
	if len(pair) > 0 && pair[0] != nil {
		pm = pair[0]
	}
	hosted, err := app.New(cfg)
	if err != nil {
		return err
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	errCh := make(chan error, 1)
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
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	rest := newRESTHandler(hosted.Gate())
	mux.Handle("POST /v1/command", rest)
	mux.Handle("POST /v1/query", rest)
	mux.HandleFunc("POST /v1/ops/pair", pm.HandleOpsRedeem)
	mux.Handle("/mcp", mcp.New(hosted.Gate(), cfg.Kernel.PipelinesDir))
	httpSrv := &http.Server{Addr: cfg.Server.HTTP.Addr, Handler: mux, ReadHeaderTimeout: cfg.Server.HTTP.ReadHeaderTimeout}
	ln, err := net.Listen("tcp", cfg.Server.HTTP.Addr)
	if err != nil {
		cancel()
		_ = hosted.Stop(context.Background())
		return err
	}
	go func() {
		if serveErr := httpSrv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- serveErr
		}
	}()
	select {
	case <-ctx.Done():
		cancel()
		runErr := <-errCh
		stopErr := hosted.Stop(context.Background())
		shutdownCtx, stop := context.WithTimeout(context.Background(), cfg.Server.HTTP.ShutdownTimeout)
		defer stop()
		_ = httpSrv.Shutdown(shutdownCtx)
		if runErr != nil && !errors.Is(runErr, context.Canceled) {
			return errors.Join(runErr, stopErr)
		}
		return stopErr
	case err := <-errCh:
		_ = httpSrv.Close()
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
