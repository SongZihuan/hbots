package e2e_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/botgate/internal/engine"
	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	"github.com/SongZihuan/hbots/botgate/pkg/plugin"
)

type captureSysPlugin struct {
	syncGot  map[string]string
	asyncGot map[string]string
}

func (p *captureSysPlugin) Name() string { return "capture-sys" }

func (p *captureSysPlugin) Register(r plugin.Registrar) error {
	r.RegisterStep(&captureSysStep{plugin: p, stepType: "capture.sys_sync", async: false})
	r.RegisterStep(&captureSysStep{plugin: p, stepType: "capture.sys_async", async: true})
	r.RegisterSecretProvider("env", staticSecrets{"GITHUB_TOKEN": "gh-token", "OTHER": "hidden"})
	return nil
}

type staticSecrets map[string]string

func (s staticSecrets) Get(_ context.Context, key string) (string, error) {
	if v, ok := s[key]; ok {
		return v, nil
	}
	return "", errMissingSecret
}

type errString string

func (e errString) Error() string { return string(e) }

var errMissingSecret = errString("missing secret")

type captureSysStep struct {
	plugin   *captureSysPlugin
	stepType string
	async    bool
}

func (s *captureSysStep) Type() string { return s.stepType }
func (s *captureSysStep) Capabilities() plugin.StepCapabilities {
	modes := plugin.StepSync
	if s.async {
		modes = plugin.StepAsync
	}
	return plugin.StepCapabilities{ReadOnly: true, Modes: modes}
}
func (s *captureSysStep) Execute(ctx context.Context, step gate.StepSpec, state *plugin.StepState) (map[string]any, error) {
	got := map[string]string{}
	for _, key := range []string{"run_id", "pipeline", "stage", "actor_id"} {
		val, err := state.Vars.Get(ctx, "sys", key)
		if err != nil {
			return nil, err
		}
		got[key] = val
	}
	if s.async {
		s.plugin.asyncGot = got
	} else {
		s.plugin.syncGot = got
	}
	if _, err := state.Vars.Get(ctx, "env", "HOME"); err == nil {
		return nil, errString("unbound vars namespace env should be rejected")
	}
	if token, err := plugin.ResolveSecrets(ctx, step.Config["token"], state.Secrets); err != nil {
		return nil, err
	} else if token != "gh-token" {
		return nil, errString("expected explicit env.GITHUB_TOKEN to resolve")
	}
	if _, err := state.Secrets.Get(ctx, "env", "OTHER"); err == nil {
		return nil, errString("unpassed env.OTHER should be rejected")
	}
	if _, err := state.Secrets.Get(ctx, "runner", "missing"); err == nil {
		return nil, errString("missing runner secret should fail")
	}
	return map[string]any{"ok": true}, nil
}

func TestStepSysInjectionAndSecretClipping(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	pipeDir := filepath.Join(tmp, "pipelines")
	if err := os.MkdirAll(pipeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	syncStar := `pipeline(name = "sys-sync", kind = "command", mode = "sync")
def guard(ctx, inputs):
    return True
def run(ctx, inputs, env):
    env.capture.sys_sync(token = ctx.secret("env", "GITHUB_TOKEN"))
    return {"ok": True}
`
	asyncStar := `pipeline(name = "sys-async", kind = "command", mode = "async")
def guard(ctx, inputs):
    return True
def run(ctx, inputs, env):
    env.capture.sys_async(token = ctx.secret("env", "GITHUB_TOKEN"))
    return {"ok": True}
`
	if err := os.WriteFile(filepath.Join(pipeDir, "sys-sync.star"), []byte(syncStar), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pipeDir, "sys-async.star"), []byte(asyncStar), 0o644); err != nil {
		t.Fatal(err)
	}

	plug := &captureSysPlugin{}
	inst, cleanup := bootTestInstance(t, engine.Config{
		DBPath:          filepath.Join(tmp, "botgate.db"),
		WorkflowsDBPath: filepath.Join(tmp, "workflows.db"),
		PipelinesDir:    pipeDir,
	}, plug)
	defer cleanup()

	syncRes, err := inst.Gate.Command(ctx, gate.ExecuteRequest{PipelineName: "sys-sync"})
	if err != nil {
		t.Fatalf("sync command: %v", err)
	}
	if plug.syncGot["pipeline"] != "sys-sync" || plug.syncGot["stage"] != "run" || plug.syncGot["run_id"] == "" {
		t.Fatalf("sync sys = %#v result=%#v", plug.syncGot, syncRes)
	}

	asyncRes, err := inst.Gate.Command(ctx, gate.ExecuteRequest{PipelineName: "sys-async"})
	if err != nil {
		t.Fatalf("async command: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		run, err := inst.Engine.Store.GetRun(ctx, asyncRes.RunID)
		if err == nil && run != nil && run.Status == gate.RunCompleted {
			break
		}
		if err == nil && run != nil && run.Status == gate.RunFailed {
			t.Fatalf("async run failed: %s", run.Error)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if plug.asyncGot["pipeline"] != "sys-async" || plug.asyncGot["stage"] != "run" || plug.asyncGot["run_id"] != asyncRes.RunID {
		t.Fatalf("async sys = %#v", plug.asyncGot)
	}
}
