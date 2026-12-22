// Package repinit performs the one-shot hbots init flow for a new GitHub repository.
package repinit

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	authsvc "github.com/SongZihuan/hbots/botgate/pkg/services/auth"
	"github.com/SongZihuan/hbots/hbots/internal/clientcfg"
	"github.com/SongZihuan/hbots/hbots/internal/server/workspace"
)

const (
	DefaultWorkspace = "./.botgate"
	botSubject       = "bot"
	botScope         = "bot"
	approverSubject  = "human-approver"
	approverScope    = "ops-approver"
)

var repoPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,37}[A-Za-z0-9])?/[A-Za-z0-9._-]{1,100}$`)

// Options controls hbots init.
type Options struct {
	Repo, Workspace, GatewayURL, ConfigPath string
	Stdout                                  io.Writer
}

// Result is the non-secret summary of a completed init.
type Result struct {
	Workspace, ConfigPath, BotToken, ApproverToken string
}

// ParseRepo validates owner/name.
func ParseRepo(repo string) (owner, name string, err error) {
	repo = strings.TrimSpace(repo)
	if !repoPattern.MatchString(repo) {
		return "", "", fmt.Errorf("仓库格式必须是 owner/name，收到 %q", repo)
	}
	owner, name, _ = strings.Cut(repo, "/")
	return owner, name, nil
}

// Run initializes the workspace, pins the repository, issues tokens, and writes ~/.hbots config.
func Run(ctx context.Context, opts Options) (Result, error) {
	owner, name, err := ParseRepo(opts.Repo)
	if err != nil {
		return Result{}, err
	}
	wsDir := workspace.ResolveWorkspace(opts.Workspace)
	if strings.TrimSpace(opts.Workspace) == "" {
		wsDir = workspace.ResolveWorkspace(DefaultWorkspace)
	}
	gateway := strings.TrimSpace(opts.GatewayURL)
	if gateway == "" {
		gateway = clientcfg.DefaultGatewayURL
	}
	cfgPath, err := clientcfg.ResolvePath(opts.ConfigPath)
	if err != nil {
		return Result{}, err
	}
	if err := refuseExistingWorkspaceIdentities(ctx, wsDir); err != nil {
		return Result{}, err
	}
	wsCfg, err := workspace.Init(ctx, wsDir)
	if err != nil {
		return Result{}, err
	}
	wsDir = filepath.Dir(wsCfg)
	store, pipeDir, err := openWorkspaceState(wsCfg)
	if err != nil {
		return Result{}, err
	}
	if err := refuseExistingIdentities(ctx, store); err != nil {
		return Result{}, err
	}
	if err := pinGitHubFlow(pipeDir, owner, name); err != nil {
		return Result{}, err
	}
	if err := ensureLocalNotify(wsCfg, pipeDir, gateway); err != nil {
		return Result{}, err
	}
	if err := workspace.Validate(wsDir); err != nil {
		return Result{}, err
	}
	out := opts.Stdout
	if out == nil {
		out = os.Stdout
	}
	botToken, approverToken, issued, err := issueIdentities(ctx, store)
	if err != nil {
		return Result{}, err
	}
	if err := clientcfg.Save(cfgPath, clientcfg.Config{GatewayURL: gateway, AccessToken: approverToken, Profile: approverSubject, Subject: approverSubject}); err != nil {
		rollbackIssued(ctx, store, issued)
		return Result{}, err
	}
	_, _ = fmt.Fprintf(out, "已完成新仓初始化：%s/%s\n  工作区: %s\n  人类配置: %s\n  网关: %s\n", owner, name, wsDir, cfgPath, gateway)
	_, _ = fmt.Fprintf(out, "Bot Token（仅显示一次，请立即保存）：\n%s\n", botToken)
	_, _ = fmt.Fprintf(out, "审批人 Token 已写入人类客户端配置（0600），不会再次完整打印。\n")
	_, _ = fmt.Fprintf(out, "下一步请在服务端终端导出 GitHub 带外密钥并启动网关：\n  export GITHUB_TOKEN=...\n  hbots serve -c %s --validate\n", wsCfg)
	return Result{Workspace: wsDir, ConfigPath: cfgPath, BotToken: botToken, ApproverToken: approverToken}, nil
}

func pinGitHubFlow(dir, owner, name string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	ownerRe := regexp.MustCompile(`(?m)^(\s*)owner = "[^"]*"`)
	nameRe := regexp.MustCompile(`(?m)^(\s{8,})name = "[^"]*"`)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".star") || (!strings.HasPrefix(entry.Name(), "githubflow.") && entry.Name() != "github.release.star") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		src := string(raw)
		if !strings.Contains(src, "owner = ") {
			continue
		}
		src = ownerRe.ReplaceAllString(src, `${1}owner = "`+owner+`"`)
		src = nameRe.ReplaceAllString(src, `${1}name = "`+name+`"`)
		if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
			return err
		}
	}
	return nil
}

func ensureLocalNotify(cfgPath, pipeDir, gateway string) error {
	for _, name := range []string{"notify.send.star", "notify.pull.star"} {
		if _, err := os.Stat(filepath.Join(pipeDir, name)); err != nil {
			return fmt.Errorf("notify 本地通知出口未接通：缺少 %s", filepath.Join(pipeDir, name))
		}
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		return err
	}
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return err
	}
	plugins, _ := doc["plugins"].(map[string]any)
	if plugins == nil {
		plugins = map[string]any{}
		doc["plugins"] = plugins
	}
	notify, _ := plugins["notify"].(map[string]any)
	if notify == nil {
		notify = map[string]any{}
		plugins["notify"] = notify
	}
	notify["enabled"] = true
	cfg, _ := notify["config"].(map[string]any)
	if cfg == nil {
		cfg = map[string]any{}
		notify["config"] = cfg
	}
	if url, _ := cfg["webhook_url"].(string); strings.TrimSpace(url) == "" {
		cfg["adapter"] = "local"
	}
	if addr, ok := localListenAddr(gateway); ok {
		server, _ := doc["server"].(map[string]any)
		if server == nil {
			server = map[string]any{}
			doc["server"] = server
		}
		httpCfg, _ := server["http"].(map[string]any)
		if httpCfg == nil {
			httpCfg = map[string]any{}
			server["http"] = httpCfg
		}
		httpCfg["addr"] = addr
	}
	out, err := yaml.Marshal(doc)
	if err != nil {
		return err
	}
	return os.WriteFile(cfgPath, out, 0o644)
}

func localListenAddr(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" || u.Port() == "" {
		return "", false
	}
	host := u.Hostname()
	if !strings.EqualFold(host, "localhost") {
		ip := net.ParseIP(host)
		if ip == nil || (!ip.IsLoopback() && !ip.IsUnspecified()) {
			return "", false
		}
	}
	return net.JoinHostPort(host, u.Port()), true
}

func refuseExistingWorkspaceIdentities(ctx context.Context, workspace string) error {
	cfgPath := filepath.Join(workspace, "config.yaml")
	if _, err := os.Stat(cfgPath); err != nil {
		return nil
	}
	store, _, err := openWorkspaceState(cfgPath)
	if err != nil {
		return err
	}
	return refuseExistingIdentities(ctx, store)
}

func openWorkspaceState(cfgPath string) (*authsvc.TokenStore, string, error) {
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		return nil, "", err
	}
	var doc struct {
		Engine struct {
			PipelinesDir string `yaml:"pipelines_dir"`
		} `yaml:"engine"`
		Plugins map[string]struct {
			Config map[string]any `yaml:"config"`
		} `yaml:"plugins"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, "", err
	}
	authDB := "./data/auth.db"
	if spec, ok := doc.Plugins["auth"]; ok {
		if rawDB, _ := spec.Config["db_path"].(string); strings.TrimSpace(rawDB) != "" {
			authDB = rawDB
		}
	}
	authDB = workspace.AbsFromConfig(cfgPath, authDB)
	if authDB == "" || authDB == ":memory:" {
		return nil, "", fmt.Errorf("token 命令需要文件型 plugins.auth.config.db_path")
	}
	pipeDir := strings.TrimSpace(doc.Engine.PipelinesDir)
	if pipeDir == "" {
		pipeDir = "./pipelines"
	}
	store, err := authsvc.OpenTokenStore(filepath.Join(filepath.Dir(authDB), "tokens.json"))
	return store, workspace.AbsFromConfig(cfgPath, pipeDir), err
}

func refuseExistingIdentities(ctx context.Context, store *authsvc.TokenStore) error {
	existing, err := store.List(ctx)
	if err != nil {
		return err
	}
	for _, item := range existing {
		if !item.Revoked && (item.Subject == botSubject || item.Subject == approverSubject) {
			return fmt.Errorf("工作区已有 bot 或 human-approver Token，未重新签发")
		}
	}
	return nil
}

func issueIdentities(ctx context.Context, store *authsvc.TokenStore) (string, string, []string, error) {
	if err := refuseExistingIdentities(ctx, store); err != nil {
		return "", "", nil, err
	}
	botToken, botInfo, err := store.Issue(ctx, botSubject, []string{botScope})
	if err != nil {
		return "", "", nil, err
	}
	approverToken, approverInfo, err := store.Issue(ctx, approverSubject, []string{approverScope})
	if err != nil {
		_ = store.Delete(ctx, botInfo.ID)
		return "", "", nil, err
	}
	return botToken, approverToken, []string{botInfo.ID, approverInfo.ID}, nil
}

func rollbackIssued(ctx context.Context, store *authsvc.TokenStore, ids []string) {
	for _, id := range ids {
		_ = store.Delete(ctx, id)
	}
}
