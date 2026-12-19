package demo

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"text/template"
	"time"

	"github.com/SongZihuan/hbots/botgate/internal/app"
	"github.com/SongZihuan/hbots/botgate/pkg/client/httpapi"
	authsvc "github.com/SongZihuan/hbots/botgate/pkg/services/auth"
	channelsvc "github.com/SongZihuan/hbots/botgate/pkg/services/channel"
	webhooksvc "github.com/SongZihuan/hbots/botgate/pkg/services/webhook"
)

//go:embed resource/config.yaml
var defaultConfigTemplate string

const (
	// DefaultDir is the isolated workspace directory for demo config, databases, and pipelines.
	DefaultDir = "./.botgate-demo"
	// DefaultHTTPAddr is the default listen address for Core BotGate API (`botgate demo server run`).
	DefaultHTTPAddr = ":8080"
	// DefaultServerURL is the default Core BotGate URL for `botgate demo client`.
	DefaultServerURL = "http://127.0.0.1:8080"
	// DefaultGatewayAddr is the default listen address for Demo peripheral services (channel + webhook).
	DefaultGatewayAddr = ":8081"
	// DefaultGatewayURL is the default Demo peripheral gateway URL for `botgate demo client`.
	DefaultGatewayURL = "http://127.0.0.1:8081"

	// DemoBotID and DemoBotToken are the seeded Bot credentials for demo flows.
	DemoBotID    = "sales-bot"
	DemoBotToken = "bg_bot_7f3a9c"

	// DemoHumanID and DemoHumanToken are the seeded Human approver credentials for demo flows.
	DemoHumanID    = "ops-lead"
	DemoHumanToken = "bg_human_4e8d2b"

	// DemoWebhookID, DemoWebhookToken, and DemoWebhookSecret are the seeded Webhook gateway credentials.
	DemoWebhookID     = "webhook-gateway"
	DemoWebhookToken  = "bg_webhook_9c2e1a"
	DemoWebhookSecret = "whsec_demo_botgate_2026"

	// DemoGitHubFlowID and DemoGitHubFlowToken are the seeded GitHubFlow poller credentials.
	DemoGitHubFlowID    = "githubflow-gateway"
	DemoGitHubFlowToken = "bg_githubflow_3a7c1d"
)

// Layout describes all paths inside a demo sandbox directory.
type Layout struct {
	Dir             string
	ConfigPath      string
	DataDir         string
	PipelinesDir    string
	CoreDBPath      string
	WorkflowsDBPath string
	AuthDBPath      string
	KVDBPath        string
	InboxDBPath     string
	WorksDBPath     string
	CronDBPath      string
}

// ResolveLayout computes the sandbox directory layout for dir (defaulting to DefaultDir).
func ResolveLayout(dir string) Layout {
	if strings.TrimSpace(dir) == "" {
		dir = DefaultDir
	}
	clean := filepath.Clean(dir)
	dataDir := filepath.Join(clean, "data")
	return Layout{
		Dir:             clean,
		ConfigPath:      filepath.Join(clean, "config.yaml"),
		DataDir:         dataDir,
		PipelinesDir:    filepath.Join(clean, "pipelines"),
		CoreDBPath:      filepath.Join(dataDir, "botgate.db"),
		WorkflowsDBPath: filepath.Join(dataDir, "workflows.db"),
		AuthDBPath:      filepath.Join(dataDir, "auth.db"),
		KVDBPath:        filepath.Join(dataDir, "kv.db"),
		InboxDBPath:     filepath.Join(dataDir, "inbox.db"),
		WorksDBPath:     filepath.Join(dataDir, "works.db"),
		CronDBPath:      filepath.Join(dataDir, "cron.db"),
	}
}

// Identities returns the built-in demo actors seeded into auth.db.
func Identities() []*authsvc.Identity {
	return []*authsvc.Identity{
		{
			ID:            DemoBotID,
			Source:        "local",
			ExternalID:    DemoBotID,
			Name:          "Sales Bot",
			Token:         DemoBotToken,
			Roles:         []string{"bot", "sales"},
			ChannelType:   "sse",
			ChannelConfig: map[string]string{},
		},
		{
			ID:            DemoHumanID,
			Source:        "local",
			ExternalID:    DemoHumanID,
			Name:          "Ops Lead (Human)",
			Token:         DemoHumanToken,
			Roles:         []string{"human", "ops-approver"},
			ChannelType:   "cli",
			ChannelConfig: map[string]string{},
		},
		{
			ID:            DemoWebhookID,
			Source:        "local",
			ExternalID:    DemoWebhookID,
			Name:          "Webhook Gateway",
			Token:         DemoWebhookToken,
			Roles:         []string{"system", "webhook"},
			ChannelType:   "webhook",
			ChannelConfig: map[string]string{},
		},
		{
			ID:            DemoGitHubFlowID,
			Source:        "local",
			ExternalID:    DemoGitHubFlowID,
			Name:          "GitHubFlow Poller",
			Token:         DemoGitHubFlowToken,
			Roles:         []string{"system", "githubflow"},
			ChannelType:   "cli",
			ChannelConfig: map[string]string{},
		},
	}
}

// ResolveToken resolves an actor alias ("bot"/"sales-bot", "human"/"ops-lead") or explicit token.
// An explicit token always takes precedence over actor alias.
func ResolveToken(actor, explicitToken string) (string, error) {
	if explicitToken != "" {
		return explicitToken, nil
	}
	switch strings.ToLower(strings.TrimSpace(actor)) {
	case "":
		return "", nil
	case "bot", DemoBotID:
		return DemoBotToken, nil
	case "human", DemoHumanID:
		return DemoHumanToken, nil
	default:
		return "", fmt.Errorf("unknown demo actor %q (expected bot, human, %s, or %s)", actor, DemoBotID, DemoHumanID)
	}
}

// InitSummary reports the artifacts created or verified by Init.
type InitSummary struct {
	Layout           Layout
	ConfigCreated    bool
	PipelinesWritten int
	DBPath           string
	AuthDBPath       string
	PipelinesDir     string
}

// Init initializes an isolated demo sandbox directory:
// creates directories, writes a default config.yaml (if absent), initializes Core DB,
// seeds demo identities in auth.db, and materializes embedded demo pipelines.
func Init(ctx context.Context, dir string, setOverrides []string) (InitSummary, error) {
	layout := ResolveLayout(dir)
	if err := os.MkdirAll(layout.DataDir, 0o755); err != nil {
		return InitSummary{}, err
	}
	if err := os.MkdirAll(layout.PipelinesDir, 0o755); err != nil {
		return InitSummary{}, err
	}

	configCreated, err := writeDefaultConfig(layout)
	if err != nil {
		return InitSummary{}, err
	}

	cfg, err := app.LoadConfig(layout.ConfigPath, setOverrides)
	if err != nil {
		return InitSummary{}, err
	}

	appSummary, err := app.Init(ctx, cfg)
	if err != nil {
		return InitSummary{}, err
	}

	authDBPath, err := seedAuth(ctx, cfg, layout.AuthDBPath)
	if err != nil {
		return InitSummary{}, err
	}

	written, err := WritePipelines(appSummary.PipelinesDir)
	if err != nil {
		return InitSummary{}, err
	}

	return InitSummary{
		Layout:           layout,
		ConfigCreated:    configCreated,
		PipelinesWritten: written,
		DBPath:           appSummary.DBPath,
		AuthDBPath:       authDBPath,
		PipelinesDir:     appSummary.PipelinesDir,
	}, nil
}

// Serve loads the demo sandbox config (or explicit configFile) and starts both the Core
// BotGate server (default :8080) and the Demo peripheral gateway (default :8081) hosting
// `/channel/*` (SSE + messages) and `/webhook/*` (external webhook ingress).
func Serve(ctx context.Context, dir, configFile, gatewayAddr string, setOverrides []string) error {
	layout := ResolveLayout(dir)
	cfgPath := strings.TrimSpace(configFile)
	if cfgPath == "" {
		cfgPath = layout.ConfigPath
		if _, err := os.Stat(cfgPath); errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("demo config %q not found; run `botgate demo server init` first", cfgPath)
		}
	}

	cfg, err := app.LoadConfig(cfgPath, setOverrides)
	if err != nil {
		return err
	}

	a, err := app.Build(cfg)
	if err != nil {
		return err
	}
	defer func() { _ = a.Close() }()

	if strings.TrimSpace(gatewayAddr) == "" {
		gatewayAddr = DefaultGatewayAddr
	}

	authDBPath := resolveAuthDBPath(cfg, layout.AuthDBPath)
	authService := authsvc.New(authDBPath)
	if err := authService.Open(); err != nil {
		return fmt.Errorf("open demo auth service: %w", err)
	}
	defer func() { _ = authService.Close() }()

	channelService := channelsvc.New(layout.InboxDBPath)
	if err := channelService.Open(); err != nil {
		return fmt.Errorf("open demo channel service: %w", err)
	}
	defer func() { _ = channelService.Close() }()

	coreURL := listenAddrToBaseURL(cfg.Server.HTTP.Addr)
	webhookGateway := webhooksvc.NewGateway(
		httpapi.New(httpapi.Config{
			BaseURL: coreURL,
			Token:   DemoWebhookToken,
		}),
		webhooksvc.GatewayConfig{
			PipelineName: "webhook.emit",
			Secret:       DemoWebhookSecret,
		},
	)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	mux.Handle("/channel/", http.StripPrefix("/channel", channelService.Handler(authService.ResolveTargetID)))
	mux.Handle("/webhook/", http.StripPrefix("/webhook", webhookGateway.Handler()))

	a.AddBackground("demo-gateway", func(runCtx context.Context) error {
		httpSrv := &http.Server{
			Addr:              gatewayAddr,
			Handler:           mux,
			ReadHeaderTimeout: 10 * time.Second,
		}
		errCh := make(chan error, 1)
		go func() {
			log.Printf("[demo-gateway] listening on %s (routes: /channel/*, /webhook/*)", gatewayAddr)
			if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- err
			}
			close(errCh)
		}()

		select {
		case <-runCtx.Done():
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = httpSrv.Shutdown(shutdownCtx)
			return nil
		case err := <-errCh:
			return err
		}
	})

	return a.Run(ctx)
}

func resolveAuthDBPath(cfg app.Config, fallback string) string {
	spec := cfg.PluginSpecOf("auth")
	if spec.Config != nil {
		if raw, ok := spec.Config["db_path"].(string); ok && strings.TrimSpace(raw) != "" {
			return raw
		}
	}
	return fallback
}

func listenAddrToBaseURL(addr string) string {
	a := strings.TrimSpace(addr)
	if a == "" {
		return DefaultServerURL
	}
	if strings.HasPrefix(a, "http://") || strings.HasPrefix(a, "https://") {
		return strings.TrimRight(a, "/")
	}
	if strings.HasPrefix(a, ":") {
		return "http://127.0.0.1" + a
	}
	return "http://" + a
}

func seedAuth(ctx context.Context, cfg app.Config, fallbackDBPath string) (string, error) {
	spec := cfg.PluginSpecOf("auth")
	if !spec.IsEnabled() {
		return "", nil
	}
	dbPath := resolveAuthDBPath(cfg, fallbackDBPath)
	svc := authsvc.New(dbPath)
	if err := svc.SeedIdentities(ctx, Identities()); err != nil {
		return "", err
	}
	_ = svc.Close()
	return dbPath, nil
}

func writeDefaultConfig(layout Layout) (bool, error) {
	if _, err := os.Stat(layout.ConfigPath); err == nil {
		return false, nil
	}

	tmpl, err := template.New("config.yaml").Parse(defaultConfigTemplate)
	if err != nil {
		return false, fmt.Errorf("parse embedded demo config template: %w", err)
	}

	var buf bytes.Buffer
	err = tmpl.Execute(&buf, struct {
		Dir             string
		HTTPAddr        string
		ChannelEndpoint string
		GitHubFlowToken string
	}{
		Dir:             filepath.ToSlash(layout.Dir),
		HTTPAddr:        DefaultHTTPAddr,
		ChannelEndpoint: DefaultGatewayURL + "/channel",
		GitHubFlowToken: DemoGitHubFlowToken,
	})
	if err != nil {
		return false, fmt.Errorf("render demo config template: %w", err)
	}

	if err := os.WriteFile(layout.ConfigPath, buf.Bytes(), 0o644); err != nil {
		return false, err
	}
	return true, nil
}
