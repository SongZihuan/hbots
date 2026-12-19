package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
)

// Config holds HTTP transport runtime options.
type Config struct {
	Addr              string        `koanf:"addr" json:"addr" yaml:"addr"`
	ReadHeaderTimeout time.Duration `koanf:"read_header_timeout" json:"read_header_timeout" yaml:"read_header_timeout"`
	ShutdownTimeout   time.Duration `koanf:"shutdown_timeout" json:"shutdown_timeout" yaml:"shutdown_timeout"`
}

// DefaultConfig returns sensible defaults for the HTTP API server.
func DefaultConfig() Config {
	return Config{
		Addr:              ":8080",
		ReadHeaderTimeout: 10 * time.Second,
		ShutdownTimeout:   5 * time.Second,
	}
}

// Validate checks HTTP Server configuration invariants.
func (c Config) Validate() error {
	if c.Addr == "" {
		return fmt.Errorf("http.addr is required")
	}
	if c.ReadHeaderTimeout <= 0 {
		return fmt.Errorf("http.read_header_timeout must be > 0, got %s", c.ReadHeaderTimeout)
	}
	if c.ShutdownTimeout <= 0 {
		return fmt.Errorf("http.shutdown_timeout must be > 0, got %s", c.ShutdownTimeout)
	}
	return nil
}

func (c Config) normalized() Config {
	def := DefaultConfig()
	if c.Addr == "" {
		c.Addr = def.Addr
	}
	if c.ReadHeaderTimeout <= 0 {
		c.ReadHeaderTimeout = def.ReadHeaderTimeout
	}
	if c.ShutdownTimeout <= 0 {
		c.ShutdownTimeout = def.ShutdownTimeout
	}
	return c
}

// Server exposes BotGate's core HTTP API (/v1/command, /v1/query, /healthz) by wrapping gate.Gate.
// Notice: HTTP Server performs ZERO authentication; it simply forwards inbound headers/tokens
// into ExecuteRequest.Secrets (`secrets.runner`) so each pipeline's guard_* stage verifies
// credentials via mounted plugins.
type Server struct {
	cfg  Config
	gate gate.Gate
	mux  *http.ServeMux
}

// NewServer constructs an HTTP API Server wrapping g with the given Config.
func NewServer(cfg Config, g gate.Gate) *Server {
	s := &Server{
		cfg:  cfg.normalized(),
		gate: g,
		mux:  http.NewServeMux(),
	}
	s.registerRoutes()
	return s
}

// Handler returns the underlying net/http Handler.
func (s *Server) Handler() http.Handler {
	return s.mux
}

// Run starts listening and serving HTTP traffic until ctx is cancelled or a fatal listen error occurs.
func (s *Server) Run(ctx context.Context) error {
	httpSrv := &http.Server{
		Addr:              s.cfg.Addr,
		Handler:           s.mux,
		ReadHeaderTimeout: s.cfg.ReadHeaderTimeout,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Printf("[http-api] listening on %s", s.cfg.Addr)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), s.cfg.ShutdownTimeout)
		defer cancel()
		_ = httpSrv.Shutdown(shutdownCtx)
		return nil
	case err := <-errCh:
		return err
	}
}

func (s *Server) registerRoutes() {
	s.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	// Core's 2 unified interfaces: Command & Query.
	s.mux.HandleFunc("POST /v1/command", s.handleCommand)
	s.mux.HandleFunc("POST /v1/query", s.handleQuery)
}

func extractSecrets(r *http.Request) map[string]string {
	secrets := map[string]string{}
	hdr := r.Header.Get("Authorization")
	token := strings.TrimSpace(strings.TrimPrefix(hdr, "Bearer"))
	if token == "" {
		token = r.URL.Query().Get("token")
	}
	if token != "" {
		secrets["token"] = token
	}
	if sig := r.Header.Get("X-Signature"); sig != "" {
		secrets["signature"] = sig
	}
	if sig256 := r.Header.Get("X-Hub-Signature-256"); sig256 != "" {
		secrets["hub_signature_256"] = sig256
	}
	if len(secrets) == 0 {
		return nil
	}
	return secrets
}

type executePayload struct {
	Pipeline string         `json:"pipeline"`
	Inputs   map[string]any `json:"inputs"`
}

func (s *Server) handleCommand(w http.ResponseWriter, r *http.Request) {
	var body executePayload
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json body"})
		return
	}
	res, err := s.gate.Command(r.Context(), gate.ExecuteRequest{
		PipelineName: body.Pipeline,
		Inputs:       body.Inputs,
		Secrets:      extractSecrets(r),
	})
	if err != nil {
		writeError(w, err)
		return
	}
	status := http.StatusOK
	if res.Status == gate.RunPending || res.Status == gate.RunRunning || res.Status == gate.RunWaiting {
		status = http.StatusAccepted
	}
	writeJSON(w, status, res)
}

func (s *Server) handleQuery(w http.ResponseWriter, r *http.Request) {
	var body executePayload
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json body"})
		return
	}
	res, err := s.gate.Query(r.Context(), gate.ExecuteRequest{
		PipelineName: body.Pipeline,
		Inputs:       body.Inputs,
		Secrets:      extractSecrets(r),
	})
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, gate.ErrUnauthorized):
		status = http.StatusUnauthorized
	case errors.Is(err, gate.ErrForbidden), errors.Is(err, gate.ErrGuardDenied):
		status = http.StatusForbidden
	case errors.Is(err, gate.ErrCallLimitExceeded):
		status = http.StatusTooManyRequests
	case errors.Is(err, gate.ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, gate.ErrInvalidState):
		status = http.StatusConflict
	case errors.Is(err, gate.ErrInvalidKind):
		status = http.StatusBadRequest
	}
	writeJSON(w, status, map[string]string{"error": err.Error()})
}
