package e2e_test

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/botgate"
	"github.com/SongZihuan/hbots/contract"
)

type captureSysPlugin struct {
	mu       sync.Mutex
	syncGot  map[string]string
	asyncGot map[string]string
	done     chan struct{}
}

func (p *captureSysPlugin) Name() string { return "capture-sys" }

func (p *captureSysPlugin) Register(r contract.Registrar) error {
	r.RegisterStep(&captureSysStep{plugin: p, stepType: "capture.sys_sync", async: false})
	r.RegisterStep(&captureSysStep{plugin: p, stepType: "capture.sys_async", async: true})
	r.RegisterSecretProvider("env", staticSecrets{"API_TOKEN": "tok-value", "OTHER": "hidden"})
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
func (s *captureSysStep) Capabilities() contract.StepCapabilities {
	modes := contract.StepSync
	if s.async {
		modes = contract.StepAsync
	}
	return contract.StepCapabilities{ReadOnly: true, Modes: modes}
}
func (s *captureSysStep) Execute(ctx context.Context, step contract.StepSpec, state *contract.StepState) (map[string]any, error) {
	got := map[string]string{}
	for _, key := range []string{"run_id", "pipeline", "stage", "actor_id"} {
		val, err := state.Vars.Get(ctx, "sys", key)
		if err != nil {
			return nil, err
		}
		got[key] = val
	}
	if _, err := state.Vars.Get(ctx, "env", "HOME"); err == nil {
		return nil, errString("unbound vars namespace env should be rejected")
	}
	if token, err := contract.ResolveSecrets(ctx, step.Config["token"], state.Secrets); err != nil {
		return nil, err
	} else if token != "tok-value" {
		return nil, errString("expected explicit env.API_TOKEN to resolve")
	}
	if _, err := state.Secrets.Get(ctx, "env", "OTHER"); err == nil {
		return nil, errString("unpassed env.OTHER should be rejected")
	}
	if _, err := state.Secrets.Get(ctx, "runner", "missing"); err == nil {
		return nil, errString("missing runner secret should fail")
	}

	s.plugin.mu.Lock()
	if s.async {
		s.plugin.asyncGot = got
		if s.plugin.done != nil {
			select {
			case <-s.plugin.done:
			default:
				close(s.plugin.done)
			}
		}
	} else {
		s.plugin.syncGot = got
	}
	s.plugin.mu.Unlock()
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
    env.capture.sys_sync(token = ctx.secret("env", "API_TOKEN"))
    return {"ok": True}
`
	asyncStar := `pipeline(name = "sys-async", kind = "command", mode = "async")
def guard(ctx, inputs):
    return True
def run(ctx, inputs, env):
    env.capture.sys_async(token = ctx.secret("env", "API_TOKEN"))
    return {"ok": True}
`
	if err := os.WriteFile(filepath.Join(pipeDir, "sys-sync.star"), []byte(syncStar), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pipeDir, "sys-async.star"), []byte(asyncStar), 0o644); err != nil {
		t.Fatal(err)
	}

	plug := &captureSysPlugin{done: make(chan struct{})}
	inst, cleanup := bootInstance(t, botgate.Config{
		DBPath:          filepath.Join(tmp, "botgate.db"),
		WorkflowsDBPath: filepath.Join(tmp, "workflows.db"),
		PipelinesDir:    pipeDir,
	}, plug)
	defer cleanup()

	syncRes, err := inst.Command(ctx, botgate.ExecuteRequest{PipelineName: "sys-sync"})
	if err != nil {
		t.Fatalf("sync command: %v", err)
	}
	plug.mu.Lock()
	syncGot := plug.syncGot
	plug.mu.Unlock()
	if syncGot["pipeline"] != "sys-sync" || syncGot["stage"] != "run" || syncGot["run_id"] == "" {
		t.Fatalf("sync sys = %#v result=%#v", syncGot, syncRes)
	}

	asyncRes, err := inst.Command(ctx, botgate.ExecuteRequest{PipelineName: "sys-async"})
	if err != nil {
		t.Fatalf("async command: %v", err)
	}
	select {
	case <-plug.done:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for async step")
	}
	plug.mu.Lock()
	asyncGot := plug.asyncGot
	plug.mu.Unlock()
	if asyncGot["pipeline"] != "sys-async" || asyncGot["stage"] != "run" || asyncGot["run_id"] != asyncRes.RunID {
		t.Fatalf("async sys = %#v", asyncGot)
	}
}
