package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"text/template"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/SongZihuan/hbots/botgate/cmd/botgate/render"
	"github.com/SongZihuan/hbots/botgate/internal/app"
	"github.com/SongZihuan/hbots/botgate/internal/validate"
	"github.com/SongZihuan/hbots/botgate/pkg/client/httpapi"
	authsvc "github.com/SongZihuan/hbots/botgate/pkg/services/auth"
)

const defaultProdDir = "./.botgate"

type prodLayout struct {
	Dir          string
	ConfigPath   string
	DataDir      string
	PipelinesDir string
	AuthDBPath   string
}

func resolveProdLayout(dir string) prodLayout {
	if strings.TrimSpace(dir) == "" {
		dir = defaultProdDir
	}
	clean := filepath.Clean(dir)
	dataDir := filepath.Join(clean, "data")
	return prodLayout{
		Dir:          clean,
		ConfigPath:   filepath.Join(clean, "config.yaml"),
		DataDir:      dataDir,
		PipelinesDir: filepath.Join(clean, "pipelines"),
		AuthDBPath:   filepath.Join(dataDir, "auth.db"),
	}
}

func newInitCmd() *cobra.Command {
	var (
		dir     string
		setList []string
	)
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Initialize a production BotGate workspace with random credentials",
		Example: `  botgate init
  botgate init --dir ./.botgate
  botgate init --set server.http.addr=:9090`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProdInit(cmd, dir, setList)
		},
	}
	cmd.Flags().StringVar(&dir, "dir", defaultProdDir, "Production workspace directory")
	cmd.Flags().StringArrayVar(&setList, "set", nil, "Override any config key via key=value (repeatable)")
	return cmd
}

func runProdInit(cmd *cobra.Command, dir string, setList []string) error {
	layout := resolveProdLayout(dir)
	if err := os.MkdirAll(layout.Dir, 0o755); err != nil {
		return err
	}

	created, err := writeProdConfig(layout)
	if err != nil {
		return err
	}

	cfg, err := app.LoadConfig(layout.ConfigPath, setList)
	if err != nil {
		return err
	}
	if created || len(setList) > 0 {
		if err := persistResolvedConfig(layout, cfg); err != nil {
			return err
		}
	}

	if err := os.MkdirAll(filepath.Dir(cfg.Engine.DBPath), 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.Engine.PipelinesDir, 0o755); err != nil {
		return err
	}
	if err := writeProdPipelines(cfg.Engine.PipelinesDir); err != nil {
		return err
	}
	if _, err := app.Init(cmd.Context(), cfg); err != nil {
		return err
	}

	authPath := resolveAuthDBPath(cfg, layout.AuthDBPath)
	if err := os.MkdirAll(filepath.Dir(authPath), 0o755); err != nil {
		return err
	}
	svc := authsvc.New(authPath)
	defer func() { _ = svc.Close() }()

	issued, err := svc.EnsureIdentities(cmd.Context(), defaultProdIdentities())
	if err != nil {
		return err
	}

	out := cmd.OutOrStdout()
	_, _ = fmt.Fprintf(out, "已初始化 BotGate 生产工作区：\n")
	_, _ = fmt.Fprintf(out, "  工作区: %s\n", layout.Dir)
	_, _ = fmt.Fprintf(out, "  配置:   %s%s\n", layout.ConfigPath, createdSuffix(created))
	_, _ = fmt.Fprintf(out, "  流水线: %s\n", cfg.Engine.PipelinesDir)
	_, _ = fmt.Fprintf(out, "  Auth:   %s\n", authPath)

	if len(issued) == 0 {
		_, _ = fmt.Fprintln(out, "\n默认身份已存在，未重新签发 Token。如需新凭证请使用 `botgate token issue`。")
		return nil
	}

	_, _ = fmt.Fprintln(out, "\n初始凭证（仅显示一次，请立即保存；日志不会记录明文）：")
	for _, id := range []string{"admin", "bot"} {
		if token, ok := issued[id]; ok {
			_, _ = fmt.Fprintf(out, "  %s  token=%s\n", id, token)
		}
	}
	if len(issued) < 2 {
		_, _ = fmt.Fprintln(out, "部分默认身份此前已存在，其 Token 无法再次显示。")
	}
	_, _ = fmt.Fprintln(out, "\n下一步：")
	_, _ = fmt.Fprintf(out, "  botgate validate -c %s\n", layout.ConfigPath)
	_, _ = fmt.Fprintf(out, "  botgate serve -c %s\n", layout.ConfigPath)
	return nil
}

func defaultProdIdentities() []*authsvc.Identity {
	return []*authsvc.Identity{
		{
			ID:          "admin",
			Name:        "Admin",
			Roles:       []string{"admin", "human"},
			ChannelType: "cli",
		},
		{
			ID:          "bot",
			Name:        "Default Bot",
			Roles:       []string{"bot"},
			ChannelType: "cli",
		},
	}
}

func createdSuffix(created bool) string {
	if created {
		return " (新建)"
	}
	return " (已存在，保持不变)"
}

func writeProdConfig(layout prodLayout) (bool, error) {
	if _, err := os.Stat(layout.ConfigPath); err == nil {
		return false, nil
	}
	tmpl, err := template.New("config.yaml").Parse(prodConfigTemplate)
	if err != nil {
		return false, err
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, struct{ Dir string }{Dir: filepath.ToSlash(layout.Dir)}); err != nil {
		return false, err
	}
	if err := os.WriteFile(layout.ConfigPath, buf.Bytes(), 0o644); err != nil {
		return false, err
	}
	return true, nil
}

func persistResolvedConfig(layout prodLayout, cfg app.Config) error {
	raw, err := os.ReadFile(layout.ConfigPath)
	if err != nil {
		return err
	}
	doc := map[string]any{}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("读取配置以便写回生效值: %w", err)
	}

	engine := nestedMap(doc, "engine")
	engine["db_path"] = filepath.ToSlash(cfg.Engine.DBPath)
	engine["workflows_db_path"] = filepath.ToSlash(cfg.Engine.WorkflowsDBPath)
	engine["pipelines_dir"] = filepath.ToSlash(cfg.Engine.PipelinesDir)
	if cfg.Engine.WorkerName != "" {
		engine["worker_name"] = cfg.Engine.WorkerName
	}
	callLimits := nestedMap(engine, "call_limits")
	callLimits["max_depth"] = cfg.Engine.CallLimits.MaxDepth
	callLimits["max_calls"] = cfg.Engine.CallLimits.MaxCalls

	server := nestedMap(doc, "server")
	httpCfg := nestedMap(server, "http")
	httpCfg["addr"] = cfg.Server.HTTP.Addr
	if cfg.Server.HTTP.ReadHeaderTimeout > 0 {
		httpCfg["read_header_timeout"] = cfg.Server.HTTP.ReadHeaderTimeout.String()
	}
	if cfg.Server.HTTP.ShutdownTimeout > 0 {
		httpCfg["shutdown_timeout"] = cfg.Server.HTTP.ShutdownTimeout.String()
	}

	plugins := nestedMap(doc, "plugins")
	for name, spec := range cfg.Plugins {
		pluginDoc := nestedMap(plugins, name)
		if spec.Enabled != nil {
			pluginDoc["enabled"] = *spec.Enabled
		}
		if len(spec.Config) > 0 {
			cfgDoc := nestedMap(pluginDoc, "config")
			for k, v := range spec.Config {
				cfgDoc[k] = v
			}
		}
	}
	authDoc := nestedMap(plugins, "auth")
	authCfg := nestedMap(authDoc, "config")
	if rawPath, _ := authCfg["db_path"].(string); strings.TrimSpace(rawPath) == "" {
		authCfg["db_path"] = filepath.ToSlash(layout.AuthDBPath)
	}

	out, err := yaml.Marshal(doc)
	if err != nil {
		return err
	}
	header := []byte("# Generated by \"botgate init\".\n")
	if !bytes.HasPrefix(out, []byte("#")) {
		out = append(header, out...)
	}
	return os.WriteFile(layout.ConfigPath, out, 0o644)
}

func nestedMap(parent map[string]any, key string) map[string]any {
	if parent == nil {
		return map[string]any{}
	}
	switch cur := parent[key].(type) {
	case map[string]any:
		return cur
	case map[any]any:
		converted := make(map[string]any, len(cur))
		for k, v := range cur {
			converted[fmt.Sprint(k)] = v
		}
		parent[key] = converted
		return converted
	default:
		created := map[string]any{}
		parent[key] = created
		return created
	}
}

func writeProdPipelines(dir string) error {
	for name, src := range prodPipelines {
		target := filepath.Join(dir, name)
		if _, err := os.Stat(target); err == nil {
			continue
		}
		if err := os.WriteFile(target, []byte(src), 0o644); err != nil {
			return err
		}
	}
	return nil
}

func newServeCmd() *cobra.Command {
	var (
		configFile string
		setList    []string
		precheck   bool
	)
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Start the BotGate HTTP server and plugin host from config",
		Example: `  botgate serve -c config.yaml
  botgate serve -c .botgate/config.yaml --validate
  botgate serve -c config.yaml --set server.http.addr=:9090`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfgPath, err := resolveConfigPath(configFile)
			if err != nil {
				return err
			}
			cfg, err := app.LoadConfig(cfgPath, setList)
			if err != nil {
				return err
			}
			if precheck {
				if err := runValidate(cfg); err != nil {
					return err
				}
			}
			return app.Serve(cmd.Context(), cfg)
		},
	}
	cmd.Flags().StringVarP(&configFile, "config", "c", "", "Config file path (default: ./config.yaml or ./.botgate/config.yaml)")
	cmd.Flags().StringArrayVar(&setList, "set", nil, "Override any config key via key=value (repeatable)")
	cmd.Flags().BoolVar(&precheck, "validate", false, "Run offline pipeline validation before serving")
	return cmd
}

func newValidateCmd() *cobra.Command {
	var (
		configFile string
		setList    []string
	)
	cmd := &cobra.Command{
		Use:   "validate",
		Short: "Offline-check config.yaml and *.star pipelines",
		Example: `  botgate validate -c config.yaml
  botgate validate -c .botgate/config.yaml`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfgPath, err := resolveConfigPath(configFile)
			if err != nil {
				return err
			}
			cfg, err := app.LoadConfig(cfgPath, setList)
			if err != nil {
				return fmt.Errorf("配置校验失败: %w", err)
			}
			if err := runValidate(cfg); err != nil {
				return err
			}
			_, _ = fmt.Fprintln(cmd.OutOrStdout(), "校验通过：配置与流水线均符合默认鉴权守卫规则。")
			return nil
		},
	}
	cmd.Flags().StringVarP(&configFile, "config", "c", "", "Config file path (default: ./config.yaml or ./.botgate/config.yaml)")
	cmd.Flags().StringArrayVar(&setList, "set", nil, "Override any config key via key=value (repeatable)")
	return cmd
}

func runValidate(cfg app.Config) error {
	report := validate.Check(validate.Options{
		PipelinesDir: cfg.Engine.PipelinesDir,
		Plugins:      cfg.Plugins,
	})
	return report.Error()
}

func newProdClientCmd() *cobra.Command {
	flags := &demoClientFlags{
		Server:  envOr("BOTGATE_CLI_SERVER", httpapi.DefaultBaseURL),
		Token:   os.Getenv("BOTGATE_CLI_TOKEN"),
		Format:  "auto",
		Timeout: envDurationOr("BOTGATE_CLI_TIMEOUT", httpapi.DefaultTimeout),
	}
	cmd := &cobra.Command{
		Use:   "client",
		Short: "Call BotGate command/query APIs in production",
	}
	cmd.PersistentFlags().StringVar(&flags.Server, "server", flags.Server, "BotGate core server URL (env: BOTGATE_CLI_SERVER)")
	cmd.PersistentFlags().StringVar(&flags.Token, "token", flags.Token, "Agent token (env: BOTGATE_CLI_TOKEN)")
	cmd.PersistentFlags().StringVar(&flags.Format, "format", flags.Format, "Output format: auto, pretty, or json")
	cmd.PersistentFlags().DurationVar(&flags.Timeout, "timeout", flags.Timeout, "HTTP client timeout (env: BOTGATE_CLI_TIMEOUT)")

	build := func() (*httpapi.Client, error) {
		if strings.TrimSpace(flags.Token) == "" {
			return nil, fmt.Errorf("缺少身份 Token：请设置 --token 或环境变量 BOTGATE_CLI_TOKEN")
		}
		return httpapi.New(httpapi.Config{
			BaseURL: flags.Server,
			Token:   flags.Token,
			Timeout: flags.Timeout,
		}), nil
	}
	cmd.AddCommand(newProtocolCommands(build, nil, func() string { return "" }, func() string { return flags.Format })...)
	cmd.AddCommand(&cobra.Command{
		Use:   "healthz",
		Short: "Check server liveness (=> GET /healthz)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			c := httpapi.New(httpapi.Config{BaseURL: flags.Server, Timeout: flags.Timeout})
			resp, err := c.Healthz(cmd.Context())
			return handleResponse(cmd, nil, flags.Format, render.ResponseMeta{Command: "healthz"}, resp, err)
		},
	})
	return cmd
}

func newTokenCmd() *cobra.Command {
	var (
		configFile string
		setList    []string
	)
	cmd := &cobra.Command{
		Use:   "token",
		Short: "Issue, list, and revoke local identity tokens",
	}
	cmd.PersistentFlags().StringVarP(&configFile, "config", "c", "", "Config file path used to locate auth.db")
	cmd.PersistentFlags().StringArrayVar(&setList, "set", nil, "Override any config key via key=value (repeatable)")

	open := func(ctx context.Context) (*authsvc.Service, error) {
		cfgPath, err := resolveConfigPath(configFile)
		if err != nil {
			return nil, err
		}
		cfg, err := app.LoadConfig(cfgPath, setList)
		if err != nil {
			return nil, err
		}
		svc := authsvc.New(resolveAuthDBPath(cfg, "./data/auth.db"))
		if err := svc.Open(); err != nil {
			return nil, err
		}
		return svc, nil
	}

	var (
		id    string
		name  string
		roles []string
	)
	issue := &cobra.Command{
		Use:   "issue",
		Short: "Issue a new random token for a local identity",
		RunE: func(cmd *cobra.Command, _ []string) error {
			svc, err := open(cmd.Context())
			if err != nil {
				return err
			}
			defer func() { _ = svc.Close() }()
			token, err := svc.IssueToken(cmd.Context(), &authsvc.Identity{
				ID:    id,
				Name:  name,
				Roles: roles,
			})
			if err != nil {
				return err
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "已为身份 %s 签发 Token（仅显示一次，请立即保存）：\n%s\n", id, token)
			return nil
		},
	}
	issue.Flags().StringVar(&id, "id", "", "Identity ID")
	issue.Flags().StringVar(&name, "name", "", "Display name")
	issue.Flags().StringSliceVar(&roles, "role", nil, "Role (repeatable)")
	_ = issue.MarkFlagRequired("id")

	list := &cobra.Command{
		Use:   "list",
		Short: "List identities without printing plaintext tokens",
		RunE: func(cmd *cobra.Command, _ []string) error {
			svc, err := open(cmd.Context())
			if err != nil {
				return err
			}
			defer func() { _ = svc.Close() }()
			items, err := svc.List(cmd.Context())
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if len(items) == 0 {
				_, _ = fmt.Fprintln(out, "当前没有身份。")
				return nil
			}
			for _, item := range items {
				status, redacted := identityListStatus(item)
				_, _ = fmt.Fprintf(out, "id=%s name=%s source=%s roles=%s status=%s token=%s\n",
					item.ID, item.Name, item.Source, strings.Join(item.Roles, ","), status, redacted)
			}
			return nil
		},
	}

	var revokeID string
	revoke := &cobra.Command{
		Use:   "revoke",
		Short: "Revoke the local token of an identity",
		RunE: func(cmd *cobra.Command, _ []string) error {
			svc, err := open(cmd.Context())
			if err != nil {
				return err
			}
			defer func() { _ = svc.Close() }()
			if err := svc.RevokeToken(cmd.Context(), revokeID); err != nil {
				return err
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "已吊销身份 %s 的 Token。\n", revokeID)
			return nil
		},
	}
	revoke.Flags().StringVar(&revokeID, "id", "", "Identity ID")
	_ = revoke.MarkFlagRequired("id")

	cmd.AddCommand(issue, list, revoke)
	return cmd
}

func resolveConfigPath(explicit string) (string, error) {
	if strings.TrimSpace(explicit) != "" {
		return explicit, nil
	}
	for _, candidate := range []string{"config.yaml", filepath.Join(defaultProdDir, "config.yaml")} {
		if _, err := os.Stat(candidate); err == nil {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("未找到配置文件：请使用 -c 指定，或先运行 botgate init")
}

func identityListStatus(item *authsvc.Identity) (status, redacted string) {
	if item == nil {
		return "unknown", ""
	}
	if item.Token != "" {
		return "active", authsvc.RedactToken(item.Token)
	}
	if item.Source != "" && item.Source != "local" {
		return "external", ""
	}
	return "revoked", ""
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

const prodConfigTemplate = `# Generated by "botgate init".
engine:
  db_path: "{{.Dir}}/data/botgate.db"
  workflows_db_path: "{{.Dir}}/data/workflows.db"
  pipelines_dir: "{{.Dir}}/pipelines"

server:
  http:
    addr: ":8080"

plugins:
  auth:
    enabled: true
    config:
      db_path: "{{.Dir}}/data/auth.db"
  kv:
    enabled: true
    config:
      db_path: "{{.Dir}}/data/kv.db"
  channel:
    enabled: true
    config:
      db_path: "{{.Dir}}/data/inbox.db"
  work:
    enabled: true
    config:
      db_path: "{{.Dir}}/data/works.db"
  cron:
    enabled: true
    config:
      db_path: "{{.Dir}}/data/cron.db"
`

var prodPipelines = map[string]string{
	"auth.me.star": `pipeline(
    name = "auth.me",
    kind = "query",
    mode = "sync",
    description = "查看当前 Token 对应的身份信息",
)

def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True

def run(ctx, inputs, env):
    return env.auth.me(token = ctx.secret("runner", "token"))
`,
	"pipeline.list.star": `pipeline(
    name = "pipeline.list",
    kind = "query",
    mode = "sync",
    description = "列出当前服务已加载的流水线",
)

def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True

def run(ctx, inputs, env):
    return env.sys.list_pipelines()
`,
}
