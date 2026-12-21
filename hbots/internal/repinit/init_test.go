package repinit

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SongZihuan/hbots/botgate/host"
	"github.com/SongZihuan/hbots/hbots/internal/clientcfg"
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
	for _, name := range []string{"githubflow.pr.star", "githubflow.ci.star", "githubflow.lock.star"} {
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
	if err := host.Validate(workspace); err != nil {
		t.Fatalf("validate: %v", err)
	}
	store, err := host.OpenTokenStore(workspace)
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
	saved, err := clientcfg.Load(cfgPath)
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
	if !strings.Contains(out.String(), res.BotToken) || !strings.Contains(out.String(), "GITHUB_TOKEN") || !strings.Contains(out.String(), "botgate serve") {
		t.Fatalf("summary missing bot token or next-step hint:\n%s", out.String())
	}
	cfgRaw, _ := os.ReadFile(filepath.Join(workspace, "config.yaml"))
	if !strings.Contains(string(cfgRaw), "adapter: local") {
		t.Fatalf("notify local outlet not connected:\n%s", cfgRaw)
	}
}
