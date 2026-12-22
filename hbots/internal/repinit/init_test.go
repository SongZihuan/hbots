package repinit

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SongZihuan/hbots/hbots/internal/client/config"
	wscfg "github.com/SongZihuan/hbots/hbots/internal/server/workspace"
)

func TestParseRepoRejectsInvalidFormat(t *testing.T) {
	for _, repo := range []string{"", "onlyname", "owner/", "/name", "owner/name/extra", "bad owner/name"} {
		if _, _, err := ParseRepo(repo); err == nil {
			t.Fatalf("expected invalid repo %q", repo)
		}
	}
	owner, name, err := ParseRepo("SongZihuan/hbots")
	if err != nil || owner != "SongZihuan" || name != "hbots" {
		t.Fatalf("ParseRepo = %s %s %v", owner, name, err)
	}
}

func TestRunPinsRepoIssuesTokensAndValidatesWorkspace(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "ws")
	cfgPath := filepath.Join(root, ".hbots", "config.yaml")
	var out bytes.Buffer
	res, err := Run(context.Background(), Options{
		Repo: "acme/widgets", Workspace: workspace, GatewayURL: "http://127.0.0.1:8080", ConfigPath: cfgPath, Stdout: &out,
	})
	if err != nil {
		t.Fatalf("init: %v\n%s", err, out.String())
	}
	for _, name := range []string{"githubflow.pr.star", "githubflow.ci.star", "githubflow.lock.star", "github.release.star"} {
		raw, err := os.ReadFile(filepath.Join(workspace, "pipelines", name))
		if err != nil {
			t.Fatal(err)
		}
		src := string(raw)
		if !strings.Contains(src, `owner = "acme"`) || !strings.Contains(src, `name = "widgets"`) {
			t.Fatalf("%s was not pinned:\n%s", name, src)
		}
		if strings.Contains(src, `owner = "example"`) || strings.Contains(src, `name = "demo"`) {
			t.Fatalf("%s still has template repo identity:\n%s", name, src)
		}
	}
	if err := wscfg.Validate(workspace); err != nil {
		t.Fatalf("validate: %v", err)
	}
	store, err := wscfg.OpenTokenStore(workspace)
	if err != nil {
		t.Fatal(err)
	}
	botID, err := store.Verify(context.Background(), res.BotToken)
	if err != nil || botID.ID != "bot" {
		t.Fatalf("bot token verify: id=%v err=%v", botID, err)
	}
	humanID, err := store.Verify(context.Background(), res.ApproverToken)
	if err != nil || humanID.ID != "human-approver" {
		t.Fatalf("approver token verify: id=%v err=%v", humanID, err)
	}
	if !strings.Contains(strings.Join(botID.Roles, ","), "bot") || !strings.Contains(strings.Join(humanID.Roles, ","), "ops-approver") {
		t.Fatalf("unexpected roles bot=%v human=%v", botID.Roles, humanID.Roles)
	}
	saved, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if saved.AccessToken != res.ApproverToken || saved.GatewayURL != "http://127.0.0.1:8080" {
		t.Fatalf("saved client config = %+v", saved)
	}
	raw, _ := os.ReadFile(cfgPath)
	if strings.Contains(string(raw), "GITHUB_TOKEN") || strings.Contains(out.String(), res.ApproverToken) {
		t.Fatalf("client config or summary leaked secrets:\nfile=%s\nout=%s", raw, out.String())
	}
	if !strings.Contains(out.String(), res.BotToken) || !strings.Contains(out.String(), "GITHUB_TOKEN") || !strings.Contains(out.String(), "hbots serve") {
		t.Fatalf("summary missing bot token or next-step hint:\n%s", out.String())
	}
	cfgRaw, _ := os.ReadFile(filepath.Join(workspace, "config.yaml"))
	if !strings.Contains(string(cfgRaw), "adapter: local") {
		t.Fatalf("notify local outlet not connected:\n%s", cfgRaw)
	}
}

func TestRunNormalizesDotWorkspace(t *testing.T) {
	root := t.TempDir()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(cwd) })
	decoy := filepath.Join(root, "pipelines")
	if err := os.MkdirAll(decoy, 0o755); err != nil {
		t.Fatal(err)
	}
	decoyFile := filepath.Join(decoy, "githubflow.pr.star")
	if err := os.WriteFile(decoyFile, []byte("owner = \"keep\"\nname = \"me\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(root, ".hbots", "config.yaml")
	res, err := Run(context.Background(), Options{Repo: "acme/widgets", Workspace: ".", ConfigPath: cfgPath, Stdout: ioDiscard()})
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(res.Workspace) != ".botgate" {
		t.Fatalf("workspace = %q, want .botgate", res.Workspace)
	}
	raw, err := os.ReadFile(filepath.Join(root, ".botgate", "pipelines", "githubflow.pr.star"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `owner = "acme"`) {
		t.Fatalf("normalized workspace was not pinned:\n%s", raw)
	}
	kept, err := os.ReadFile(decoyFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(kept) != "owner = \"keep\"\nname = \"me\"\n" {
		t.Fatalf("cwd pipelines were rewritten:\n%s", kept)
	}
}

func TestRunRollsBackTokensWhenClientConfigSaveFails(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "ws")
	badCfg := filepath.Join(root, "not-a-file")
	if err := os.MkdirAll(badCfg, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(context.Background(), Options{Repo: "acme/widgets", Workspace: workspace, ConfigPath: badCfg, Stdout: ioDiscard()}); err == nil {
		t.Fatal("expected save failure")
	}
	store, err := wscfg.OpenTokenStore(workspace)
	if err != nil {
		t.Fatal(err)
	}
	items, err := store.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if item.Subject == "bot" || item.Subject == "human-approver" {
			t.Fatalf("failed init left token subject=%s", item.Subject)
		}
	}
	cfgPath := filepath.Join(root, ".hbots", "config.yaml")
	if _, err := Run(context.Background(), Options{Repo: "acme/widgets", Workspace: workspace, ConfigPath: cfgPath, Stdout: ioDiscard()}); err != nil {
		t.Fatalf("retry after rollback: %v", err)
	}
}

func TestRunRefusesRepeatInitWithoutRepinning(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "ws")
	cfgPath := filepath.Join(root, ".hbots", "config.yaml")
	if _, err := Run(context.Background(), Options{Repo: "acme/widgets", Workspace: workspace, ConfigPath: cfgPath, Stdout: ioDiscard()}); err != nil {
		t.Fatal(err)
	}
	beforePipe, err := os.ReadFile(filepath.Join(workspace, "pipelines", "githubflow.pr.star"))
	if err != nil {
		t.Fatal(err)
	}
	beforeCfg, err := os.ReadFile(filepath.Join(workspace, "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Run(context.Background(), Options{Repo: "other/repo", Workspace: workspace, ConfigPath: cfgPath, Stdout: ioDiscard()}); err == nil {
		t.Fatal("expected repeat init to fail")
	}
	afterPipe, err := os.ReadFile(filepath.Join(workspace, "pipelines", "githubflow.pr.star"))
	if err != nil {
		t.Fatal(err)
	}
	afterCfg, err := os.ReadFile(filepath.Join(workspace, "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if string(beforePipe) != string(afterPipe) || string(beforeCfg) != string(afterCfg) {
		t.Fatal("repeat init mutated workspace files before refusal")
	}
	if !strings.Contains(string(afterPipe), `owner = "acme"`) || strings.Contains(string(afterPipe), `owner = "other"`) {
		t.Fatalf("repeat init mutated pinned repo:\n%s", afterPipe)
	}
}

func TestRunIgnoresBotgateEnvWhenCheckingExistingTokens(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "ws")
	cfgPath := filepath.Join(root, ".hbots", "config.yaml")
	if _, err := Run(context.Background(), Options{Repo: "acme/widgets", Workspace: workspace, ConfigPath: cfgPath, Stdout: ioDiscard()}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(workspace, "pipelines", "githubflow.pr.star"))
	if err != nil {
		t.Fatal(err)
	}
	override := filepath.Join(root, "override")
	if err := os.MkdirAll(override, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BOTGATE_PLUGINS__AUTH__CONFIG__DB_PATH", filepath.Join(override, "auth.db"))
	t.Setenv("BOTGATE_ENGINE__PIPELINES_DIR", filepath.Join(override, "pipelines"))
	if _, err := Run(context.Background(), Options{Repo: "other/repo", Workspace: workspace, ConfigPath: cfgPath, Stdout: ioDiscard()}); err == nil {
		t.Fatal("expected repeat init to fail despite BOTGATE_* overrides")
	}
	after, err := os.ReadFile(filepath.Join(workspace, "pipelines", "githubflow.pr.star"))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("BOTGATE_* override caused repeat init to rewrite workspace pipelines")
	}
}

func TestRunUsesConfiguredPipelinesDir(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "ws")
	if _, err := wscfg.Init(context.Background(), workspace); err != nil {
		t.Fatal(err)
	}
	custom := filepath.Join(workspace, "custom-pipelines")
	if err := os.Rename(filepath.Join(workspace, "pipelines"), custom); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(workspace, "config.yaml")
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	updated := strings.Replace(string(raw), "pipelines_dir: ./pipelines", "pipelines_dir: ./custom-pipelines", 1)
	if err := os.WriteFile(cfgPath, []byte(updated), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(workspace, "pipelines"), 0o755); err != nil {
		t.Fatal(err)
	}
	clientPath := filepath.Join(root, ".hbots", "config.yaml")
	if _, err := Run(context.Background(), Options{Repo: "acme/widgets", Workspace: workspace, ConfigPath: clientPath, Stdout: ioDiscard()}); err != nil {
		t.Fatal(err)
	}
	pinned, err := os.ReadFile(filepath.Join(custom, "githubflow.pr.star"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(pinned), `owner = "acme"`) {
		t.Fatalf("configured pipelines dir was not pinned:\n%s", pinned)
	}
}

func TestRunSyncsLocalGatewayURLToListenAddr(t *testing.T) {
	cases := []struct {
		name, gateway, wantAddr string
	}{
		{name: "default", gateway: "", wantAddr: "127.0.0.1:8080"},
		{name: "ipv4-custom-port", gateway: "http://127.0.0.1:18787", wantAddr: "127.0.0.1:18787"},
		{name: "ipv6-custom-port", gateway: "http://[::1]:18787", wantAddr: "[::1]:18787"},
		{name: "localhost-custom-port", gateway: "http://localhost:9090", wantAddr: "localhost:9090"},
		{name: "unspecified-local", gateway: "http://0.0.0.0:18787", wantAddr: "0.0.0.0:18787"},
		{name: "remote-https", gateway: "https://gate.example.com", wantAddr: ":8080"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			workspace := filepath.Join(root, "ws")
			cfgPath := filepath.Join(root, ".hbots", "config.yaml")
			if _, err := Run(context.Background(), Options{
				Repo: "acme/widgets", Workspace: workspace, GatewayURL: tc.gateway, ConfigPath: cfgPath, Stdout: ioDiscard(),
			}); err != nil {
				t.Fatalf("init: %v", err)
			}
			if err := wscfg.Validate(workspace); err != nil {
				t.Fatalf("validate: %v", err)
			}
			cfg, err := wscfg.LoadConfig(filepath.Join(workspace, "config.yaml"), nil)
			if err != nil {
				t.Fatalf("parse config.yaml: %v", err)
			}
			if cfg.Server.HTTP.Addr != tc.wantAddr {
				t.Fatalf("server.http.addr = %q, want %q", cfg.Server.HTTP.Addr, tc.wantAddr)
			}
		})
	}
}

func ioDiscard() *bytes.Buffer { return new(bytes.Buffer) }
