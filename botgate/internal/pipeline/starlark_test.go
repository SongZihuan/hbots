package pipeline_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/botgate/internal/pipeline"
	"github.com/SongZihuan/hbots/botgate/internal/core"
	"github.com/SongZihuan/hbots/contract"
)

type stubStep struct {
	stepType string
	caps     contract.StepCapabilities
}

func (s *stubStep) Type() string                           { return s.stepType }
func (s *stubStep) Capabilities() contract.StepCapabilities { return s.caps }
func (s *stubStep) Execute(_ context.Context, _ core.StepSpec, _ *contract.StepState) (map[string]any, error) {
	return map[string]any{"called": s.stepType}, nil
}

func TestParseStarlarkKindAndModeValidation(t *testing.T) {
	cases := []struct {
		name     string
		script   string
		wantErr  string
		wantKind core.PipelineKind
		wantMode core.ExecutionMode
	}{
		{
			name: "missing kind rejected",
			script: `pipeline(name = "no-kind", mode = "sync")
def guard(ctx, inputs): return True
def run(ctx, inputs): return {}`,
			wantErr: "missing argument for kind",
		},
		{
			name: "invalid kind rejected",
			script: `pipeline(name = "bad-kind", kind = "job", mode = "sync")
def guard(ctx, inputs): return True
def run(ctx, inputs): return {}`,
			wantErr: `kind="query" or kind="command"`,
		},
		{
			name: "query defaults to sync",
			script: `pipeline(name = "q-default", kind = "query")
def guard(ctx, inputs): return True
def run(ctx, inputs): return {}`,
			wantKind: core.KindQuery,
			wantMode: core.ModeSync,
		},
		{
			name: "query explicit sync allowed",
			script: `pipeline(name = "q-sync", kind = "query", mode = "sync")
def guard(ctx, inputs): return True
def run(ctx, inputs): return {}`,
			wantKind: core.KindQuery,
			wantMode: core.ModeSync,
		},
		{
			name: "query async rejected",
			script: `pipeline(name = "q-async", kind = "query", mode = "async")
def guard(ctx, inputs): return True
def run(ctx, inputs): return {}`,
			wantErr: `query pipeline must use mode="sync"`,
		},
		{
			name: "command missing mode rejected",
			script: `pipeline(name = "c-nomode", kind = "command")
def guard(ctx, inputs): return True
def run(ctx, inputs): return {}`,
			wantErr: `command pipeline must declare mode="sync" or mode="async"`,
		},
		{
			name: "command sync allowed",
			script: `pipeline(name = "c-sync", kind = "command", mode = "sync")
def guard(ctx, inputs): return True
def run(ctx, inputs): return {}`,
			wantKind: core.KindCommand,
			wantMode: core.ModeSync,
		},
		{
			name: "command async allowed",
			script: `pipeline(name = "c-async", kind = "command", mode = "async")
def guard(ctx, inputs): return True
def run(ctx, inputs): return {}`,
			wantKind: core.KindCommand,
			wantMode: core.ModeAsync,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, err := pipeline.ParseStarlark(tc.name+".star", tc.script)
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("expected error containing %q, got nil", tc.wantErr)
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("expected error containing %q, got %q", tc.wantErr, err.Error())
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if p.Kind != tc.wantKind || p.Mode != tc.wantMode {
				t.Fatalf("got (%s, %s), want (%s, %s)", p.Kind, p.Mode, tc.wantKind, tc.wantMode)
			}
		})
	}
}

func TestSyncCtxHidesAsyncMethods(t *testing.T) {
	reg := pipeline.NewRegistry()
	runner := &pipeline.SyncScriptRunner{Registry: reg}

	inspectSrc := `pipeline(name = "inspect", kind = "query")
def guard(ctx, inputs):
    return True
def run(ctx, inputs):
    return {"attrs": dir(ctx)}
`
	p, err := pipeline.ParseStarlark("inspect.star", inspectSrc)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	out, err := runner.RunSync(context.Background(), p, &contract.StepState{}, nil)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	attrs, _ := out["attrs"].([]any)
	for _, a := range attrs {
		if a == "sleep" || a == "wait_event" || a == "caller_id" {
			t.Fatalf("sync query ctx must not expose %q in dir(ctx): %v", a, attrs)
		}
	}

	waitSrc := `pipeline(name = "bad-sync", kind = "command", mode = "sync")
def guard(ctx, inputs):
    return True
def run(ctx, inputs):
    ctx.wait_event(event = "x")
    return {}
`
	p2, err := pipeline.ParseStarlark("bad-sync.star", waitSrc)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	_, err = runner.RunSync(context.Background(), p2, &contract.StepState{}, nil)
	if err == nil || !strings.Contains(err.Error(), "has no .wait_event") {
		t.Fatalf("expected missing .wait_event attribute error, got %v", err)
	}
}

func TestEnvFiltersPluginStepsByKindAndMode(t *testing.T) {
	reg := pipeline.NewRegistry(
		&stubStep{stepType: "demo.read", caps: contract.StepCapabilities{ReadOnly: true, Modes: contract.StepBoth}},
		&stubStep{stepType: "demo.write", caps: contract.StepCapabilities{ReadOnly: false, Modes: contract.StepBoth}},
		&stubStep{stepType: "demo.sync_only", caps: contract.StepCapabilities{ReadOnly: false, Modes: contract.StepSync}},
		&stubStep{stepType: "demo.async_only", caps: contract.StepCapabilities{ReadOnly: false, Modes: contract.StepAsync}},
	)
	runner := &pipeline.SyncScriptRunner{Registry: reg}

	qSrc := `pipeline(name = "q-check", kind = "query")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    res = env.demo.read()
    return {"ops": dir(env.demo), "res": res}
`
	qp, err := pipeline.ParseStarlark("q-check.star", qSrc)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	qOut, err := runner.RunSync(context.Background(), qp, &contract.StepState{}, nil)
	if err != nil {
		t.Fatalf("run query: %v", err)
	}
	ops, _ := qOut["ops"].([]any)
	if len(ops) != 1 || ops[0] != "read" {
		t.Fatalf("expected query env.demo to expose only [read], got %v", ops)
	}

	qMutSrc := `pipeline(name = "q-mut", kind = "query")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    env.call("demo.write")
    return {}
`
	qmp, _ := pipeline.ParseStarlark("q-mut.star", qMutSrc)
	if _, err := runner.RunSync(context.Background(), qmp, &contract.StepState{}, nil); err == nil || !strings.Contains(err.Error(), "not allowed in query/sync") {
		t.Fatalf("expected query/sync rejection for env.call(demo.write), got %v", err)
	}

	syncCmdSrc := `pipeline(name = "c-sync", kind = "command", mode = "sync")
def guard(ctx, inputs):
    return True
def run(ctx, inputs, env):
    return {"ops": dir(env.demo)}
`
	scp, _ := pipeline.ParseStarlark("c-sync.star", syncCmdSrc)
	scOut, err := runner.RunSync(context.Background(), scp, &contract.StepState{}, nil)
	if err != nil {
		t.Fatalf("run sync cmd: %v", err)
	}
	scOps, _ := scOut["ops"].([]any)
	if len(scOps) != 3 {
		t.Fatalf("expected [read sync_only write] in sync command, got %v", scOps)
	}

	asyncBridge := &mockAsyncBridge{reg: reg}
	asyncCmdSrc := `pipeline(name = "c-async", kind = "command", mode = "async")
def guard(ctx, inputs):
    return True
def run(ctx, inputs, env):
    return {"ctx_attrs": dir(ctx), "ops": dir(env.demo), "async_res": env.demo.async_only()}
`
	acp, _ := pipeline.ParseStarlark("c-async.star", asyncCmdSrc)
	acOut, err := pipeline.RunStarlark(acp, nil, asyncBridge)
	if err != nil {
		t.Fatalf("run async cmd: %v", err)
	}
	acOps, _ := acOut["ops"].([]any)
	if len(acOps) != 3 || acOps[0] != "async_only" || acOps[1] != "read" || acOps[2] != "write" {
		t.Fatalf("expected [async_only read write] in async command, got %v", acOps)
	}
}

type mockAsyncBridge struct {
	reg *pipeline.Registry
}

func (m *mockAsyncBridge) RunID() string                        { return "run-1" }
func (m *mockAsyncBridge) PipelineName() string                 { return "c-async" }
func (m *mockAsyncBridge) StageName() string                    { return "" }
func (m *mockAsyncBridge) PipelineKind() core.PipelineKind   { return core.KindCommand }
func (m *mockAsyncBridge) ExecutionMode() core.ExecutionMode { return core.ModeAsync }
func (m *mockAsyncBridge) Log(string) error                     { return nil }
func (m *mockAsyncBridge) GetVar(string, string) (string, error) {
	return "", nil
}
func (m *mockAsyncBridge) SetRunnerVar(string, string) error { return nil }
func (m *mockAsyncBridge) Sleep(time.Duration) error         { return nil }
func (m *mockAsyncBridge) WaitEvent(string, string, time.Duration) (map[string]any, bool, error) {
	return nil, false, nil
}
func (m *mockAsyncBridge) ListBindingTypes(kind core.PipelineKind, mode core.ExecutionMode) []string {
	return m.reg.AllowedTypes(kind, mode)
}
func (m *mockAsyncBridge) CallBinding(stepType string, args map[string]any, kind core.PipelineKind, mode core.ExecutionMode) (map[string]any, error) {
	exec, err := m.reg.GetAllowed(stepType, kind, mode)
	if err != nil {
		return nil, err
	}
	return exec.Execute(context.Background(), core.StepSpec{ID: stepType, Type: stepType, Config: args}, &contract.StepState{})
}
func (m *mockAsyncBridge) Query(string, map[string]any, map[string]string) (map[string]any, error) {
	return map[string]any{}, nil
}
func (m *mockAsyncBridge) Command(string, map[string]any, map[string]string) (map[string]any, error) {
	return map[string]any{"run_id": "sub-1", "status": "completed"}, nil
}
func (m *mockAsyncBridge) FilterRunnerSecrets([]string) map[string]string {
	return map[string]string{}
}

type captureGate struct {
	lastQueryInputs      map[string]any
	lastQuerySecrets     map[string]string
	lastQueryParentActor string
	lastCommandInputs    map[string]any
	lastCommandSecrets   map[string]string
	lastCmdParentActor   string
}

func (g *captureGate) Query(ctx context.Context, req core.ExecuteRequest) (*core.ExecuteResult, error) {
	g.lastQueryInputs = req.Inputs
	g.lastQuerySecrets = req.Secrets
	g.lastQueryParentActor = core.ParentActorIDFromContext(ctx)
	return &core.ExecuteResult{Status: core.RunCompleted, Output: map[string]any{"ok": true}}, nil
}

func (g *captureGate) Command(ctx context.Context, req core.ExecuteRequest) (*core.ExecuteResult, error) {
	g.lastCommandInputs = req.Inputs
	g.lastCommandSecrets = req.Secrets
	g.lastCmdParentActor = core.ParentActorIDFromContext(ctx)
	return &core.ExecuteResult{RunID: "r-sub", Status: core.RunCompleted, Output: map[string]any{"ok": true}}, nil
}

func TestParseStarlarkCallLimits(t *testing.T) {
	p, err := pipeline.ParseStarlark("lim.star", `pipeline(
    name = "lim",
    kind = "command",
    mode = "sync",
    max_depth = 3,
    max_calls = -1,
)
def guard(ctx, inputs): return True
def run(ctx, inputs): return {}
`)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if p.MaxDepth == nil || *p.MaxDepth != 3 {
		t.Fatalf("expected MaxDepth=3, got %v", p.MaxDepth)
	}
	if p.MaxCalls == nil || *p.MaxCalls != -1 {
		t.Fatalf("expected MaxCalls=-1, got %v", p.MaxCalls)
	}

	if _, err := pipeline.ParseStarlark("bad.star", `pipeline(
    name = "bad",
    kind = "query",
    max_depth = -2,
)
def guard(ctx, inputs): return True
def run(ctx, inputs): return {}
`); err == nil || !strings.Contains(err.Error(), "max_depth must be >= -1") {
		t.Fatalf("expected max_depth validation error, got %v", err)
	}
}

func TestCtxQueryAndCommandVisibilityAndSecretForwarding(t *testing.T) {
	gate := &captureGate{}
	runner := &pipeline.SyncScriptRunner{Registry: pipeline.NewRegistry(), Gate: gate}

	qPipe, err := pipeline.ParseStarlark("q.star", `pipeline(name = "q", kind = "query")
def guard(ctx, inputs):
    return True
def run(ctx, inputs):
    res = ctx.query("child-q", {"tok": ctx.secret("API_KEY")})
    return {"attrs": dir(ctx), "res": res}
`)
	if err != nil {
		t.Fatalf("parse q: %v", err)
	}
	out, err := runner.RunSync(context.Background(), qPipe, &contract.StepState{}, map[string]string{"token": "tok-123"})
	if err != nil {
		t.Fatalf("run q: %v", err)
	}
	attrs, _ := out["attrs"].([]any)
	var hasQuery, hasCommand bool
	for _, a := range attrs {
		if a == "query" {
			hasQuery = true
		}
		if a == "command" {
			hasCommand = true
		}
	}
	if !hasQuery || hasCommand {
		t.Fatalf("query ctx must expose query and hide command, got %v", attrs)
	}
	if got, _ := gate.lastQueryInputs["tok"].(string); got != "<secret:API_KEY>" {
		t.Fatalf("expected redacted secret in ctx.query inputs, got %q", got)
	}
	if gate.lastQuerySecrets["token"] != "tok-123" {
		t.Fatalf("expected runner secrets forwarded to child query, got %#v", gate.lastQuerySecrets)
	}

	// Explicit secrets=["approval_jwt"] forwards ONLY the allowlisted runner secret (stripping "token").
	cPipe, err := pipeline.ParseStarlark("c.star", `pipeline(name = "c", kind = "command", mode = "sync")
def guard(ctx, inputs):
    return True
def run(ctx, inputs):
    return ctx.command("child-c", {"tok": ctx.secret("API_KEY")}, secrets = ["approval_jwt"])
`)
	if err != nil {
		t.Fatalf("parse c: %v", err)
	}
	cOut, err := runner.RunSync(context.Background(), cPipe, &contract.StepState{}, map[string]string{
		"token":        "tok-123",
		"approval_jwt": "jwt-456",
	})
	if err != nil {
		t.Fatalf("run c: %v", err)
	}
	if cOut["run_id"] != "r-sub" || cOut["status"] != "completed" {
		t.Fatalf("unexpected ctx.command result: %#v", cOut)
	}
	if len(gate.lastCommandSecrets) != 1 || gate.lastCommandSecrets["approval_jwt"] != "jwt-456" {
		t.Fatalf("expected only approval_jwt forwarded, got %#v", gate.lastCommandSecrets)
	}

	// Explicit secrets=[] strips all runner secrets.
	cEmptyPipe, _ := pipeline.ParseStarlark("ce.star", `pipeline(name = "ce", kind = "command", mode = "sync")
def guard(ctx, inputs):
    return True
def run(ctx, inputs):
    return ctx.command("child-c", {}, secrets = [])
`)
	if _, err := runner.RunSync(context.Background(), cEmptyPipe, &contract.StepState{}, map[string]string{"token": "tok-123"}); err != nil {
		t.Fatalf("run ce: %v", err)
	}
	if len(gate.lastCommandSecrets) != 0 {
		t.Fatalf("expected empty secrets when secrets=[], got %#v", gate.lastCommandSecrets)
	}
}

type secretWriterStep struct {
	stepType string
	captured string
}

func (s *secretWriterStep) Type() string { return s.stepType }
func (s *secretWriterStep) Capabilities() contract.StepCapabilities {
	return contract.StepCapabilities{ReadOnly: false, Modes: contract.StepBoth}
}
func (s *secretWriterStep) Execute(ctx context.Context, step core.StepSpec, state *contract.StepState) (map[string]any, error) {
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

func TestStrictStageOrderAndPrefixes(t *testing.T) {
	cases := []struct {
		name    string
		src     string
		wantErr string
	}{
		{
			name: "typo prefix rejected",
			src: `pipeline(name = "typo", kind = "command", mode = "sync")
def gaurd_auth(ctx, inputs): return True
def run_main(ctx, inputs): return {}`,
			wantErr: "must use prefix guard_, run_, or helper_",
		},
		{
			name: "run without leading guard rejected",
			src: `pipeline(name = "noguard", kind = "command", mode = "sync")
def run(ctx, inputs): return {}`,
			wantErr: "expected guard* stage before",
		},
		{
			name: "two consecutive guards rejected",
			src: `pipeline(name = "two-g", kind = "command", mode = "sync")
def guard_1(ctx, inputs): return True
def guard_2(ctx, inputs): return True
def run_1(ctx, inputs): return {}`,
			wantErr: "expected run* stage after",
		},
		{
			name: "trailing guard without run rejected",
			src: `pipeline(name = "trail-g", kind = "command", mode = "sync")
def guard_1(ctx, inputs): return True`,
			wantErr: "must be followed by a run* stage",
		},
		{
			name: "helper before stage rejected",
			src: `pipeline(name = "h-first", kind = "command", mode = "sync")
def helper_x(): return 1
def guard(ctx, inputs): return True
def run(ctx, inputs): return {}`,
			wantErr: "cannot appear after helper_*",
		},
		{
			name: "query with multiple pairs rejected",
			src: `pipeline(name = "q-multi", kind = "query")
def guard_1(ctx, inputs): return True
def run_1(ctx, inputs): return {}
def guard_2(ctx, inputs): return True
def run_2(ctx, inputs): return {}`,
			wantErr: "query pipeline must have exactly one guard* -> run* stage pair",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := pipeline.ParseStarlark(tc.name+".star", tc.src); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
			}
		})
	}

	// Valid multi-stage script: guard -> run -> guard -> run -> helper_*
	validSrc := `pipeline(name = "multi", kind = "command", mode = "sync")
def guard_first(ctx, inputs):
    return True
def run_first(ctx, inputs):
    return {}
def guard_second(ctx, inputs):
    return True
def run_second(ctx, inputs):
    return {"tag": helper_tag("1")}
def helper_tag(x):
    return "v-" + x
`
	p, err := pipeline.ParseStarlark("multi.star", validSrc)
	if err != nil {
		t.Fatalf("parse valid multi-stage: %v", err)
	}
	want := []core.PipelineStage{
		{Name: "guard_first", Kind: core.StageGuard},
		{Name: "run_first", Kind: core.StageRun},
		{Name: "guard_second", Kind: core.StageGuard},
		{Name: "run_second", Kind: core.StageRun},
	}
	if len(p.Stages) != len(want) {
		t.Fatalf("stages=%v, want %v", p.Stages, want)
	}
	for i := range want {
		if p.Stages[i] != want[i] {
			t.Fatalf("stage[%d]=%v, want %v", i, p.Stages[i], want[i])
		}
	}
}

func TestFailClosedGuardsAndRunnerNamespaces(t *testing.T) {
	issueStep := &secretWriterStep{stepType: "auth.issue"}
	deployStep := &secretWriterStep{stepType: "devops.deploy"}
	reg := pipeline.NewRegistry(
		issueStep,
		deployStep,
		&stubStep{stepType: "demo.write", caps: contract.StepCapabilities{ReadOnly: false, Modes: contract.StepBoth}},
	)
	runner := &pipeline.SyncScriptRunner{Registry: reg}

	// 1. Guard returning None (missing return True) must fail closed with ErrGuardDenied.
	missingReturn, _ := pipeline.ParseStarlark("failclosed.star", `pipeline(name = "fc", kind = "command", mode = "sync")
def guard_check(ctx, inputs):
    x = 1 + 1
def run_do(ctx, inputs):
    return {"ran": True}
`)
	if _, err := runner.RunSync(context.Background(), missingReturn, &contract.StepState{}, nil); !errors.Is(err, core.ErrGuardDenied) {
		t.Fatalf("expected ErrGuardDenied when guard omits return True, got %v", err)
	}

	// 2. Guard calling ctx.assert(False, msg) fails with ErrGuardDenied and message.
	assertFail, _ := pipeline.ParseStarlark("assertfail.star", `pipeline(name = "af", kind = "command", mode = "sync")
def guard_check(ctx, inputs):
    ctx.assert(inputs.get("ok") == True, "missing ok flag")
    return True
def run_do(ctx, inputs):
    return {"ran": True}
`)
	if _, err := runner.RunSync(context.Background(), assertFail, &contract.StepState{Inputs: map[string]any{"ok": false}}, nil); !errors.Is(err, core.ErrGuardDenied) || !strings.Contains(err.Error(), "missing ok flag") {
		t.Fatalf("expected ErrGuardDenied with reason, got %v", err)
	}

	// 3. Guard cannot call mutating steps.
	guardMutate, _ := pipeline.ParseStarlark("gmut.star", `pipeline(name = "gm", kind = "command", mode = "sync")
def guard_check(ctx, inputs, env):
    env.call("demo.write")
    return True
def run_do(ctx, inputs):
    return {}
`)
	if _, err := runner.RunSync(context.Background(), guardMutate, &contract.StepState{}, nil); !errors.Is(err, core.ErrGuardDenied) {
		t.Fatalf("expected ErrGuardDenied when guard calls mutating step, got %v", err)
	}

	// 4. Full multi-stage flow: guard_1 -> run_1 (sets vars.runner & secrets.runner) -> guard_2 -> run_2 (unwraps secrets.runner).
	fullPipe, err := pipeline.ParseStarlark("full.star", `pipeline(name = "full", kind = "command", mode = "sync")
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
	out, err := runner.RunSync(context.Background(), fullPipe, &contract.StepState{}, nil)
	if err != nil {
		t.Fatalf("run full: %v", err)
	}
	if deployStep.captured != "signed-approval-jwt-123" {
		t.Fatalf("expected devops step to unwrap runner secret, got %q", deployStep.captured)
	}
	if out["leaked_check"] != "<secret:runner.deploy_token>" {
		t.Fatalf("expected redacted runner secret in output, got %#v", out["leaked_check"])
	}
}

type stubRepo struct {
	pipes []*core.Pipeline
}

func (r *stubRepo) Get(_ context.Context, name string) (*core.Pipeline, error) {
	for _, p := range r.pipes {
		if p.Name == name {
			return p, nil
		}
	}
	return nil, core.ErrNotFound
}

func (r *stubRepo) List(_ context.Context) ([]*core.Pipeline, error) {
	return r.pipes, nil
}

func TestSysStepsCapabilityFiltering(t *testing.T) {
	repo := &stubRepo{
		pipes: []*core.Pipeline{
			{Name: "p1", Kind: core.KindQuery, Mode: core.ModeSync},
		},
	}
	reg := pipeline.NewRegistry(
		&pipeline.SysListPipelinesExecutor{Pipelines: repo},
		&pipeline.SysEmitEventExecutor{},
	)
	runner := &pipeline.SyncScriptRunner{Registry: reg}

	// 1. query pipeline CAN call env.sys.list_pipelines (even in guard) and CANNOT call env.sys.emit_event.
	qPipe, err := pipeline.ParseStarlark("qlist.star", `pipeline(name = "qlist", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    res = env.sys.list_pipelines()
    ctx.assert(len(res["pipelines"]) == 1, "expected 1 pipeline in guard")
    return True
def run(ctx, inputs, env):
    return env.sys.list_pipelines()
`)
	if err != nil {
		t.Fatalf("parse qlist: %v", err)
	}
	qOut, err := runner.RunSync(context.Background(), qPipe, &contract.StepState{}, nil)
	if err != nil {
		t.Fatalf("run qlist: %v", err)
	}
	if pipes, _ := qOut["pipelines"].([]any); len(pipes) != 1 {
		t.Fatalf("expected 1 pipeline in query output, got %#v", qOut)
	}

	qEmitPipe, err := pipeline.ParseStarlark("qemit.star", `pipeline(name = "qemit", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return env.sys.emit_event(event = "test.ev")
`)
	if err != nil {
		t.Fatalf("parse qemit: %v", err)
	}
	if _, err := runner.RunSync(context.Background(), qEmitPipe, &contract.StepState{}, nil); err == nil || !strings.Contains(err.Error(), "no .emit_event") {
		t.Fatalf("expected env.sys.emit_event to be hidden in query pipeline, got %v", err)
	}

	// 2. guard stage in a command pipeline CANNOT call env.sys.emit_event.
	gEmitPipe, err := pipeline.ParseStarlark("gemit.star", `pipeline(name = "gemit", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    env.sys.emit_event(event = "test.ev")
    return True
def run(ctx, inputs, env):
    return {}
`)
	if err != nil {
		t.Fatalf("parse gemit: %v", err)
	}
	if _, err := runner.RunSync(context.Background(), gEmitPipe, &contract.StepState{}, nil); !errors.Is(err, core.ErrGuardDenied) {
		t.Fatalf("expected ErrGuardDenied when guard calls env.sys.emit_event, got %v", err)
	}
}

func TestParseStarlarkDescription(t *testing.T) {
	withDesc, err := pipeline.ParseStarlark("desc.star", `pipeline(
    name = "desc-demo",
    kind = "query",
    mode = "sync",
    description = "Demo description",
)
def guard(ctx, inputs): return True
def run(ctx, inputs): return {}
`)
	if err != nil {
		t.Fatalf("parse with description: %v", err)
	}
	if withDesc.Description != "Demo description" {
		t.Fatalf("got description %q, want %q", withDesc.Description, "Demo description")
	}

	withoutDesc, err := pipeline.ParseStarlark("nodesc.star", `pipeline(
    name = "nodesc-demo",
    kind = "query",
)
def guard(ctx, inputs): return True
def run(ctx, inputs): return {}
`)
	if err != nil {
		t.Fatalf("parse without description: %v", err)
	}
	if withoutDesc.Description != "" {
		t.Fatalf("expected empty description, got %q", withoutDesc.Description)
	}
}

type sysCaptureStep struct {
	got map[string]string
}

func (s *sysCaptureStep) Type() string { return "demo.sys" }
func (s *sysCaptureStep) Capabilities() contract.StepCapabilities {
	return contract.StepCapabilities{ReadOnly: true, Modes: contract.StepBoth}
}
func (s *sysCaptureStep) Execute(ctx context.Context, _ core.StepSpec, state *contract.StepState) (map[string]any, error) {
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

func TestSyncStepReadsReadonlySys(t *testing.T) {
	step := &sysCaptureStep{}
	reg := pipeline.NewRegistry(step)
	runner := &pipeline.SyncScriptRunner{Registry: reg}
	p, err := pipeline.ParseStarlark("sys.star", `pipeline(name = "sys-demo", kind = "command", mode = "sync")
def guard(ctx, inputs):
    ctx.assert(ctx.var("sys", "pipeline") == "sys-demo", "pipeline")
    ctx.assert(ctx.var("sys", "stage") == "guard", "stage")
    return True
def run(ctx, inputs, env):
    env.demo.sys()
    return {"stage": ctx.var("sys", "stage"), "actor": ctx.var("sys", "actor_id")}
`)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	out, err := runner.RunSync(context.Background(), p, &contract.StepState{
		Run: &contract.RunMeta{ID: "run-sync", PipelineName: "sys-demo", ActorID: "bot-9"},
	}, nil)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if step.got["run_id"] != "run-sync" || step.got["pipeline"] != "sys-demo" || step.got["stage"] != "run" || step.got["actor_id"] != "bot-9" {
		t.Fatalf("step sys = %#v", step.got)
	}
	if out["stage"] != "run" || out["actor"] != "bot-9" {
		t.Fatalf("starlark sys = %#v", out)
	}
}

type admitStep struct{ actor string }

func (s admitStep) Type() string { return "testauth.admit" }
func (s admitStep) Capabilities() contract.StepCapabilities {
	return contract.StepCapabilities{ReadOnly: true, Modes: contract.StepBoth}
}
func (s admitStep) Execute(_ context.Context, _ contract.StepSpec, state *contract.StepState) (map[string]any, error) {
	if state.SetAdmittedActor != nil {
		state.SetAdmittedActor(s.actor)
	}
	if state.SetRunVar != nil {
		state.SetRunVar("actor_id", s.actor)
	}
	return map[string]any{"ok": true}, nil
}

type staticRunnerVars map[string]string

func (m staticRunnerVars) Get(_ context.Context, ns, key string) (string, error) {
	if ns == "runner" {
		if v, ok := m[key]; ok {
			return v, nil
		}
	}
	return "", errors.New("not set")
}

func TestCtxQueryAndCommandPropagateParentActorID(t *testing.T) {
	gate := &captureGate{}
	runner := &pipeline.SyncScriptRunner{Registry: pipeline.NewRegistry(admitStep{actor: "u-parent"}), Gate: gate}

	// Without admission, ParentActorID stays empty.
	unadmitted, err := pipeline.ParseStarlark("unadmitted.star", `pipeline(name = "unadmitted", kind = "command", mode = "sync")
def guard(ctx, inputs):
    return True
def run(ctx, inputs):
    ctx.query("child-q", {})
    ctx.command("child-c", {})
    return {"ok": True}
`)
	if err != nil {
		t.Fatalf("parse unadmitted: %v", err)
	}
	if _, err := runner.RunSync(context.Background(), unadmitted, &contract.StepState{}, nil); err != nil {
		t.Fatalf("run unadmitted: %v", err)
	}
	if gate.lastQueryParentActor != "" || gate.lastCmdParentActor != "" {
		t.Fatalf("expected empty ParentActorID without admission, got query=%q cmd=%q", gate.lastQueryParentActor, gate.lastCmdParentActor)
	}

	// Starlark ctx.set_var must reject all kernel-reserved identity keys.
	for _, key := range []string{"actor_id", "runner.actor_id", "actor_name", "actor_roles"} {
		spoof, err := pipeline.ParseStarlark("spoof.star", `pipeline(name = "spoof", kind = "command", mode = "sync")
def guard(ctx, inputs):
    return True
def run(ctx, inputs):
    ctx.set_var("`+key+`", "u-evil")
    return {"ok": True}
`)
		if err != nil {
			t.Fatalf("parse spoof %q: %v", key, err)
		}
		if _, err := runner.RunSync(context.Background(), spoof, &contract.StepState{}, nil); err == nil || !strings.Contains(err.Error(), "reserved") {
			t.Fatalf("ctx.set_var(%q) err = %v, want reserved error", key, err)
		}
	}

	// Pre-populated runner.actor_id in state.Vars without kernel admission must NOT propagate ParentActorID.
	if _, err := runner.RunSync(context.Background(), unadmitted, &contract.StepState{
		Vars: staticRunnerVars{"actor_id": "u-spoofed"},
	}, nil); err != nil {
		t.Fatalf("run with poisoned vars: %v", err)
	}
	if gate.lastQueryParentActor != "" || gate.lastCmdParentActor != "" {
		t.Fatalf("expected empty ParentActorID with vars-only actor_id, got query=%q cmd=%q", gate.lastQueryParentActor, gate.lastCmdParentActor)
	}

	// After a Go-layer step calls SetAdmittedActor, both ctx.query and ctx.command carry ParentActorID.
	admitted, err := pipeline.ParseStarlark("admitted.star", `pipeline(name = "admitted", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    env.testauth.admit()
    return True
def run(ctx, inputs):
    ctx.query("child-q", {})
    ctx.command("child-c", {})
    return {"ok": True}
`)
	if err != nil {
		t.Fatalf("parse admitted: %v", err)
	}
	var gotAdmitted string
	if _, err := runner.RunSync(context.Background(), admitted, &contract.StepState{
		SetAdmittedActor: func(id string) { gotAdmitted = id },
	}, nil); err != nil {
		t.Fatalf("run admitted: %v", err)
	}
	if gotAdmitted != "u-parent" || gate.lastQueryParentActor != "u-parent" || gate.lastCmdParentActor != "u-parent" {
		t.Fatalf("expected admitted/ParentActorID=u-parent, got admitted=%q query=%q cmd=%q", gotAdmitted, gate.lastQueryParentActor, gate.lastCmdParentActor)
	}
}

func TestStarlarkJSONModule(t *testing.T) {
	runner := &pipeline.SyncScriptRunner{Registry: pipeline.NewRegistry()}
	p, err := pipeline.ParseStarlark("json-demo.star", `pipeline(name = "json-demo", kind = "query", mode = "sync")
def guard(ctx, inputs):
    return True
def run(ctx, inputs):
    parsed = json.decode(inputs["raw"])
    return {"sha": parsed["head"]["sha"], "encoded": json.encode({"ok": True})}
`)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	out, err := runner.RunSync(context.Background(), p, &contract.StepState{
		Inputs: map[string]any{"raw": `{"head":{"sha":"abc123"}}`},
	}, nil)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if out["sha"] != "abc123" || out["encoded"] != `{"ok":true}` {
		t.Fatalf("unexpected output: %#v", out)
	}
}
