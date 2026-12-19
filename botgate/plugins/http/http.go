package httpbinding

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	"github.com/SongZihuan/hbots/botgate/pkg/plugin"
)

// Config holds configuration for the outbound HTTP plugin.
type Config struct {
	Timeout          time.Duration `koanf:"timeout" json:"timeout" yaml:"timeout"`
	MaxResponseBytes int64         `koanf:"max_response_bytes" json:"max_response_bytes" yaml:"max_response_bytes"`
}

// DefaultConfig returns the default outbound HTTP plugin configuration.
func DefaultConfig() Config {
	return Config{
		Timeout:          30 * time.Second,
		MaxResponseBytes: 1 << 20, // 1 MiB
	}
}

// Validate checks outbound HTTP plugin configuration invariants.
func (c Config) Validate() error {
	if c.Timeout <= 0 {
		return fmt.Errorf("timeout must be > 0, got %s", c.Timeout)
	}
	if c.MaxResponseBytes <= 0 {
		return fmt.Errorf("max_response_bytes must be > 0, got %d", c.MaxResponseBytes)
	}
	return nil
}

// Binding registers zero-secret HTTP connector actions (`http.request`, `http.get`,
// `http.post`, `http.put`, `http.delete`) that unwrap opaque SecretRef/SecretTemplate
// markers right before performing outbound HTTP requests.
type Binding struct {
	Client           *http.Client
	MaxResponseBytes int64
}

var _ plugin.Plugin = (*Binding)(nil)

func New(client *http.Client) *Binding {
	return NewWithConfig(DefaultConfig(), client)
}

// NewWithConfig creates an outbound HTTP Binding from Config and an optional custom *http.Client.
func NewWithConfig(cfg Config, client *http.Client) *Binding {
	def := DefaultConfig()
	if cfg.Timeout <= 0 {
		cfg.Timeout = def.Timeout
	}
	if cfg.MaxResponseBytes <= 0 {
		cfg.MaxResponseBytes = def.MaxResponseBytes
	}
	if client == nil {
		client = &http.Client{Timeout: cfg.Timeout}
	}
	return &Binding{
		Client:           client,
		MaxResponseBytes: cfg.MaxResponseBytes,
	}
}

func (b *Binding) Name() string { return "http" }

func (b *Binding) Register(r plugin.Registrar) error {
	r.RegisterStep(&Executor{Client: b.Client, MaxResponseBytes: b.MaxResponseBytes, stepType: "http.request"})
	r.RegisterStep(&Executor{Client: b.Client, MaxResponseBytes: b.MaxResponseBytes, stepType: "http.get", fixedMethod: http.MethodGet})
	r.RegisterStep(&Executor{Client: b.Client, MaxResponseBytes: b.MaxResponseBytes, stepType: "http.post", fixedMethod: http.MethodPost})
	r.RegisterStep(&Executor{Client: b.Client, MaxResponseBytes: b.MaxResponseBytes, stepType: "http.put", fixedMethod: http.MethodPut})
	r.RegisterStep(&Executor{Client: b.Client, MaxResponseBytes: b.MaxResponseBytes, stepType: "http.delete", fixedMethod: http.MethodDelete})
	return nil
}

// Executor performs out-of-band HTTP requests with zero-secret injection.
type Executor struct {
	Client           *http.Client
	MaxResponseBytes int64
	stepType         string
	fixedMethod      string
}

func (e *Executor) Type() string {
	if e.stepType != "" {
		return e.stepType
	}
	return "http.request"
}

func (e *Executor) Capabilities() plugin.StepCapabilities {
	return plugin.StepCapabilities{
		ReadOnly: e.fixedMethod == http.MethodGet,
		Modes:    plugin.StepBoth,
	}
}

func (e *Executor) Execute(ctx context.Context, step gate.StepSpec, state *plugin.StepState) (map[string]any, error) {
	resolvedAny, err := plugin.ResolveSecrets(ctx, step.Config, state.Secrets)
	if err != nil {
		return nil, err
	}
	cfg, _ := resolvedAny.(map[string]any)

	method := e.fixedMethod
	if method == "" {
		method, _ = cfg["method"].(string)
	}
	if method == "" {
		method = http.MethodGet
	}

	urlStr, _ := cfg["url"].(string)
	if urlStr == "" {
		return nil, fmt.Errorf("%s missing url", e.Type())
	}

	var bodyReader io.Reader
	if jsonVal, ok := cfg["json"]; ok && jsonVal != nil {
		raw, err := json.Marshal(jsonVal)
		if err != nil {
			return nil, err
		}
		bodyReader = bytes.NewReader(raw)
	} else if bodyVal, ok := cfg["body"]; ok && bodyVal != nil {
		switch b := bodyVal.(type) {
		case string:
			bodyReader = strings.NewReader(b)
		default:
			raw, err := json.Marshal(b)
			if err != nil {
				return nil, err
			}
			bodyReader = bytes.NewReader(raw)
		}
	}

	req, err := http.NewRequestWithContext(ctx, method, urlStr, bodyReader)
	if err != nil {
		return nil, err
	}
	if headers, ok := cfg["headers"].(map[string]any); ok {
		for k, v := range headers {
			req.Header.Set(k, fmt.Sprint(v))
		}
	}
	if bodyReader != nil && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}

	client := e.Client
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	maxBytes := e.MaxResponseBytes
	if maxBytes <= 0 {
		maxBytes = 1 << 20
	}
	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes))
	if err != nil {
		return nil, err
	}

	out := map[string]any{
		"status": resp.StatusCode,
		"body":   string(respBytes),
	}
	var parsed any
	if err := json.Unmarshal(respBytes, &parsed); err == nil {
		out["json"] = parsed
	}
	if resp.StatusCode >= 400 {
		return out, fmt.Errorf("http %s %s returned %d", method, urlStr, resp.StatusCode)
	}
	return out, nil
}
