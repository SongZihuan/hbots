// Package gateway serves the public BotGate HTTP API together with /mcp.
package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"time"

	"github.com/SongZihuan/hbots/botgate"
	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	"github.com/SongZihuan/hbots/hbots/internal/server/app"
	"github.com/SongZihuan/hbots/hbots/internal/server/mcp"
)

// Serve starts BotGate on loopback and publishes REST plus /mcp on cfg.Server.HTTP.Addr.
func Serve(ctx context.Context, cfg botgate.ServerConfig) error {
	public := cfg.Server.HTTP
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	internal := ln.Addr().String()
	_ = ln.Close()
	cfg.Server.HTTP.Addr = internal
	hosted, err := botgate.Build(cfg)
	if err != nil {
		return err
	}
	defer func() { _ = hosted.Close() }()

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- hosted.Run(runCtx) }()
	if err := waitHealthz(runCtx, "http://"+internal); err != nil {
		cancel()
		runErr := <-errCh
		if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			return nil
		}
		return errors.Join(err, runErr)
	}

	target, _ := url.Parse("http://" + internal)
	mux := http.NewServeMux()
	mux.Handle("/mcp", mcp.New(hosted.Gate(), cfg.Engine.PipelinesDir))
	mux.Handle("/", httputil.NewSingleHostReverseProxy(target))
	httpSrv := &http.Server{Addr: public.Addr, Handler: mux, ReadHeaderTimeout: public.ReadHeaderTimeout}
	go func() {
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()
	select {
	case <-ctx.Done():
		shutdownCtx, stop := context.WithTimeout(context.Background(), public.ShutdownTimeout)
		defer stop()
		_ = httpSrv.Shutdown(shutdownCtx)
		cancel()
		if runErr := <-errCh; runErr != nil && !errors.Is(runErr, context.Canceled) {
			return runErr
		}
		return nil
	case err := <-errCh:
		_ = httpSrv.Close()
		return err
	}
}

// ServeApp starts the six-subsystem assembly and publishes /healthz plus /mcp.
func ServeApp(ctx context.Context, cfg app.Config) error {
	hosted, err := app.New(cfg)
	if err != nil {
		return err
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- hosted.Start(runCtx) }()
	if err := waitAppReady(runCtx, hosted, errCh); err != nil {
		cancel()
		_ = hosted.Stop(context.Background())
		if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			return nil
		}
		return err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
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
		shutdownCtx, stop := context.WithTimeout(context.Background(), cfg.Server.HTTP.ShutdownTimeout)
		defer stop()
		_ = httpSrv.Shutdown(shutdownCtx)
		cancel()
		runErr := <-errCh
		stopErr := hosted.Stop(context.Background())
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
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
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
		if hosted.Running() && hosted.Gate() != nil {
			_, _ = hosted.Gate().Query(ctx, gate.ExecuteRequest{PipelineName: "pipeline.list"})
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return fmt.Errorf("assembly kernel start timeout")
}

func waitHealthz(ctx context.Context, base string) error {
	client := &http.Client{Timeout: 200 * time.Millisecond}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		resp, err := client.Get(base + "/healthz")
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	return fmt.Errorf("botgate healthz timeout on %s", base)
}
