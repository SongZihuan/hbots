package flow_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	commonflow "github.com/SongZihuan/hbots/botgate/common/flow"
	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	"github.com/SongZihuan/hbots/botgate/flow"
	"github.com/SongZihuan/hbots/botgate/runtime"
	"github.com/SongZihuan/hbots/botgate/script"
	"github.com/SongZihuan/hbots/contract"
)

type memRunStore struct {
	runs map[string]*commonpipeline.Run
}

func newMemRunStore() *memRunStore {
	return &memRunStore{runs: map[string]*commonpipeline.Run{}}
}

func (s *memRunStore) CreateRun(_ context.Context, r *commonpipeline.Run) error {
	cp := *r
	s.runs[r.ID] = &cp
	return nil
}

func (s *memRunStore) GetRun(_ context.Context, id string) (*commonpipeline.Run, error) {
	r, ok := s.runs[id]
	if !ok {
		return nil, commonpipeline.ErrNotFound
	}
	cp := *r
	return &cp, nil
}

func (s *memRunStore) UpdateRunStatus(_ context.Context, id string, status commonpipeline.RunStatus, errMsg string) error {
	r, ok := s.runs[id]
	if !ok {
		return commonpipeline.ErrNotFound
	}
	r.Status = status
	r.Error = errMsg
	return nil
}

type stubStep struct {
	stepType string
	caps     contract.StepCapabilities
}

func (s *stubStep) Type() string                            { return s.stepType }
func (s *stubStep) Capabilities() contract.StepCapabilities { return s.caps }
func (s *stubStep) Execute(_ context.Context, _ contract.StepSpec, _ *contract.StepState) (map[string]any, error) {
	return map[string]any{"called": s.stepType}, nil
}

type secretWriterStep struct {
	stepType string
	captured string
}

func (s *secretWriterStep) Type() string { return s.stepType }
func (s *secretWriterStep) Capabilities() contract.StepCapabilities {
	return contract.StepCapabilities{ReadOnly: false, Modes: contract.StepBoth}
}
func (s *secretWriterStep) Execute(ctx context.Context, step contract.StepSpec, state *contract.StepState) (map[string]any, error) {
	switch s.stepType {
	case "auth.issue":
		state.SetRunSecret("deploy_token", "signed-approval-jwt-123")
		state.SetRunVar("approved_by", "ops-lead")
		return map[string]any{"issued": true}, nil
	case "devops.deploy":
		resolved, err := contract.ResolveSecrets(ctx, step.Config, state.Secrets)
		if err != nil {
			return nil, err
		}
		cfg, _ := resolved.(map[string]any)
		s.captured, _ = cfg["token"].(string)
		return map[string]any{"deployed": true}, nil
	}
	return map[string]any{}, nil
}

type sysCaptureStep struct {
	got map[string]string
}

func (s *sysCaptureStep) Type() string { return "demo.sys" }
func (s *sysCaptureStep) Capabilities() contract.StepCapabilities {
	return contract.StepCapabilities{ReadOnly: true, Modes: contract.StepBoth}
}
func (s *sysCaptureStep) Execute(ctx context.Context, _ contract.StepSpec, state *contract.StepState) (map[string]any, error) {
	s.got = map[string]string{}
	for _, key := range []string{"run_id", "pipeline", "stage", "actor_id"} {
		val, err := state.Vars.Get(ctx, "sys", key)
		if err != nil {
			return nil, err
		}
		s.got[key] = val
	}
	if _, err := state.Vars.Get(ctx, "env", "HOME"); err == nil {
		return nil, errors.New("unbound env namespace should be rejected")
	}
	if _, err := state.Vars.Get(ctx, "runner", "missing"); err == nil {
		return nil, errors.New("missing runner key should fail")
	}
	return map[string]any{"ok": true}, nil
}

func newTestFlow(t *testing.T, reg *runtime.Registry) (*flow.Engine, *memRunStore) {
	t.Helper()
	st := newMemRunStore()
	rtFactory := runtime.NewFactory(runtime.Deps{Registry: reg})
	eng, err := flow.New(flow.Deps{
		Store:    st,
		Scripts:  script.NewEngine(),
		Runtime:  rtFactory,
		Registry: reg,
		NewID:    func() string { return "run-sync-1" },
	})
	if err != nil {
		t.Fatalf("flow.New: %v", err)
	}
	return eng, st
}

func TestFailClosedGuardsAndRunnerNamespaces(t *testing.T) {
	issueStep := &secretWriterStep{stepType: "auth.issue"}
	deployStep := &secretWriterStep{stepType: "devops.deploy"}
	reg := runtime.NewRegistry(
		issueStep,
		deployStep,
		&stubStep{stepType: "demo.write", caps: contract.StepCapabilities{ReadOnly: false, Modes: contract.StepBoth}},
	)
	eng, st := newTestFlow(t, reg)
	ctx := context.Background()

	// 1. Guard omitting return True must fail closed with ErrGuardDenied.
	missingReturn, _ := script.ParseStarlark("failclosed.star", `pipeline(name = "fc", kind = "command", mode = "sync")
def guard_check(ctx, inputs):
    x = 1 + 1
def run_do(ctx, inputs):
    return {"ran": True}
`)
	if _, err := eng.Run(ctx, commonflow.RunRequest{Pipeline: missingReturn}); !errors.Is(err, commonpipeline.ErrGuardDenied) {
		t.Fatalf("expected ErrGuardDenied when guard omits return True, got %v", err)
	}
	if got := st.runs["run-sync-1"].Status; got != commonpipeline.RunFailed {
		t.Fatalf("expected RunFailed recorded, got %s", got)
	}

	// 2. Guard calling ctx.assert(False, msg) fails with ErrGuardDenied and message.
	assertFail, _ := script.ParseStarlark("assertfail.star", `pipeline(name = "af", kind = "command", mode = "sync")
def guard_check(ctx, inputs):
    ctx.assert(inputs.get("ok") == True, "missing ok flag")
    return True
def run_do(ctx, inputs):
    return {"ran": True}
`)
	if _, err := eng.Run(ctx, commonflow.RunRequest{Pipeline: assertFail, Inputs: map[string]any{"ok": false}}); !errors.Is(err, commonpipeline.ErrGuardDenied) || !strings.Contains(err.Error(), "missing ok flag") {
		t.Fatalf("expected ErrGuardDenied with reason, got %v", err)
	}

	// 3. Guard cannot call mutating steps.
	guardMutate, _ := script.ParseStarlark("gmut.star", `pipeline(name = "gm", kind = "command", mode = "sync")
def guard_check(ctx, inputs, env):
    env.call("demo.write")
    return True
def run_do(ctx, inputs):
    return {}
`)
	if _, err := eng.Run(ctx, commonflow.RunRequest{Pipeline: guardMutate}); !errors.Is(err, commonpipeline.ErrGuardDenied) {
		t.Fatalf("expected ErrGuardDenied when guard calls mutating step, got %v", err)
	}

	// 4. Full multi-stage flow: guard_1 -> run_1 (sets vars.runner & secrets.runner) -> guard_2 -> run_2 (unwraps secrets.runner).
	fullPipe, err := script.ParseStarlark("full.star", `pipeline(name = "full", kind = "command", mode = "sync")
def guard_request(ctx, inputs):
    ctx.assert(ctx.var("sys", "stage") == "guard_request", "wrong stage")
    return True

def run_approve(ctx, inputs, env):
    env.auth.issue()
    ctx.set_var("env_name", "prod")
    return {"step": 1}

def guard_deploy(ctx, inputs):
    ctx.assert(ctx.var("runner", "approved_by") == "ops-lead", "not approved")
    ctx.assert(ctx.var("runner", "env_name") == "prod", "missing env_name")
    return True

def run_deploy(ctx, inputs, env):
    tok = ctx.secret("runner", "deploy_token")
    env.devops.deploy(token = tok)
    return {"leaked_check": tok, "approver": ctx.var("runner", "approved_by")}
`)
	if err != nil {
		t.Fatalf("parse full: %v", err)
	}
	res, err := eng.Run(ctx, commonflow.RunRequest{Pipeline: fullPipe})
	if err != nil {
		t.Fatalf("run full: %v", err)
	}
	if res.Status != commonpipeline.RunCompleted || res.RunID != "run-sync-1" {
		t.Fatalf("unexpected run result: %+v", res)
	}
	if deployStep.captured != "signed-approval-jwt-123" {
		t.Fatalf("expected devops step to unwrap runner secret, got %q", deployStep.captured)
	}
	if res.Output["leaked_check"] != "<secret:runner.deploy_token>" {
		t.Fatalf("expected redacted runner secret in output, got %#v", res.Output["leaked_check"])
	}
}

func TestSysStepsCapabilityFiltering(t *testing.T) {
	reg := runtime.NewRegistry(
		&stubStep{stepType: "sys.list_pipelines", caps: contract.StepCapabilities{ReadOnly: true, Modes: contract.StepBoth}},
		&stubStep{stepType: "sys.emit_event", caps: contract.StepCapabilities{ReadOnly: false, Modes: contract.StepBoth}},
	)
	eng, _ := newTestFlow(t, reg)
	ctx := context.Background()

	qPipe, err := script.ParseStarlark("qlist.star", `pipeline(name = "qlist", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    res = env.sys.list_pipelines()
    ctx.assert(res["called"] == "sys.list_pipelines", "expected list_pipelines in guard")
    return True
def run(ctx, inputs, env):
    return env.sys.list_pipelines()
`)
	if err != nil {
		t.Fatalf("parse qlist: %v", err)
	}
	qRes, err := eng.Run(ctx, commonflow.RunRequest{Pipeline: qPipe})
	if err != nil {
		t.Fatalf("run qlist: %v", err)
	}
	if qRes.Output["called"] != "sys.list_pipelines" {
		t.Fatalf("expected list_pipelines output, got %#v", qRes.Output)
	}

	qEmitPipe, err := script.ParseStarlark("qemit.star", `pipeline(name = "qemit", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return env.sys.emit_event(event = "test.ev")
`)
	if err != nil {
		t.Fatalf("parse qemit: %v", err)
	}
	if _, err := eng.Run(ctx, commonflow.RunRequest{Pipeline: qEmitPipe}); err == nil || !strings.Contains(err.Error(), "no .emit_event") {
		t.Fatalf("expected env.sys.emit_event to be hidden in query pipeline, got %v", err)
	}

	gEmitPipe, err := script.ParseStarlark("gemit.star", `pipeline(name = "gemit", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    env.sys.emit_event(event = "test.ev")
    return True
def run(ctx, inputs, env):
    return {}
`)
	if err != nil {
		t.Fatalf("parse gemit: %v", err)
	}
	if _, err := eng.Run(ctx, commonflow.RunRequest{Pipeline: gEmitPipe}); !errors.Is(err, commonpipeline.ErrGuardDenied) {
		t.Fatalf("expected ErrGuardDenied when guard calls env.sys.emit_event, got %v", err)
	}
}

func TestSyncStepReadsReadonlySys(t *testing.T) {
	step := &sysCaptureStep{}
	eng, _ := newTestFlow(t, runtime.NewRegistry(step))
	p, err := script.ParseStarlark("sys.star", `pipeline(name = "sys-demo", kind = "command", mode = "sync")
def guard(ctx, inputs):
    ctx.assert(ctx.var("sys", "pipeline") == "sys-demo", "pipeline")
    ctx.assert(ctx.var("sys", "stage") == "guard", "stage")
    return True
def run(ctx, inputs, env):
    env.demo.sys()
    return {"stage": ctx.var("sys", "stage"), "run_id": ctx.var("sys", "run_id")}
`)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	res, err := eng.Run(context.Background(), commonflow.RunRequest{Pipeline: p})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if step.got["run_id"] != "run-sync-1" || step.got["pipeline"] != "sys-demo" || step.got["stage"] != "run" {
		t.Fatalf("step sys = %#v", step.got)
	}
	if res.Output["stage"] != "run" || res.Output["run_id"] != "run-sync-1" {
		t.Fatalf("starlark sys = %#v", res.Output)
	}
}

type inlineSecretStep struct {
	got string
}

func (s *inlineSecretStep) Type() string { return "inline.sec" }
func (s *inlineSecretStep) Capabilities() contract.StepCapabilities {
	return contract.StepCapabilities{ReadOnly: true, Modes: contract.StepBoth}
}
func (s *inlineSecretStep) Execute(ctx context.Context, _ contract.StepSpec, state *contract.StepState) (map[string]any, error) {
	val, err := state.Secrets.Get(ctx, "runner", "token")
	if err != nil {
		return nil, err
	}
	s.got = val
	return map[string]any{"ok": true}, nil
}

func TestInlineStepsPipelineWithRunnerSecrets(t *testing.T) {
	secStep := &inlineSecretStep{}
	eng, _ := newTestFlow(t, runtime.NewRegistry(secStep))
	pipe := &commonpipeline.Pipeline{
		Name: "inline-query",
		Kind: commonpipeline.KindQuery,
		Mode: commonpipeline.ModeSync,
		Steps: []commonpipeline.StepSpec{
			{ID: "s1", Type: "inline.sec"},
		},
	}
	res, err := eng.Run(context.Background(), commonflow.RunRequest{
		Pipeline: pipe,
		Secrets:  map[string]string{"token": "tok-inline"},
	})
	if err != nil {
		t.Fatalf("run inline steps: %v", err)
	}
	if res.Status != commonpipeline.RunCompleted || res.Output["ok"] != true || secStep.got != "tok-inline" {
		t.Fatalf("unexpected inline result: res=%+v secret=%q", res, secStep.got)
	}
}
