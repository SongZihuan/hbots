package pipeline_test

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"math/big"
	"strings"
	"testing"
	"time"

	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	"github.com/SongZihuan/hbots/botgate/internal/pipeline"
	"github.com/SongZihuan/hbots/contract"
)

type stubStep struct {
	stepType string
	caps     contract.StepCapabilities
}

func (s *stubStep) Type() string                            { return s.stepType }
func (s *stubStep) Capabilities() contract.StepCapabilities { return s.caps }
func (s *stubStep) Execute(_ context.Context, _ contract.StepSpec, _ *contract.StepState) (map[string]any, error) {
	return map[string]any{"called": s.stepType}, nil
}

func TestParseStarlarkKindAndModeValidation(t *testing.T) {
	cases := []struct {
		name     string
		script   string
		wantErr  string
		wantKind commonpipeline.PipelineKind
		wantMode commonpipeline.ExecutionMode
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
			wantKind: commonpipeline.KindQuery,
			wantMode: commonpipeline.ModeSync,
		},
		{
			name: "query explicit sync allowed",
			script: `pipeline(name = "q-sync", kind = "query", mode = "sync")
def guard(ctx, inputs): return True
def run(ctx, inputs): return {}`,
			wantKind: commonpipeline.KindQuery,
			wantMode: commonpipeline.ModeSync,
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
			wantKind: commonpipeline.KindCommand,
			wantMode: commonpipeline.ModeSync,
		},
		{
			name: "command async allowed",
			script: `pipeline(name = "c-async", kind = "command", mode = "async")
def guard(ctx, inputs): return True
def run(ctx, inputs): return {}`,
			wantKind: commonpipeline.KindCommand,
			wantMode: commonpipeline.ModeAsync,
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

func (m *mockAsyncBridge) RunID() string                     { return "run-1" }
func (m *mockAsyncBridge) PipelineName() string              { return "c-async" }
func (m *mockAsyncBridge) StageName() string                 { return "" }
func (m *mockAsyncBridge) PipelineKind() commonpipeline.PipelineKind   { return commonpipeline.KindCommand }
func (m *mockAsyncBridge) ExecutionMode() commonpipeline.ExecutionMode { return commonpipeline.ModeAsync }
func (m *mockAsyncBridge) Log(string) error                  { return nil }
func (m *mockAsyncBridge) GetVar(string, string) (string, error) {
	return "", nil
}
func (m *mockAsyncBridge) SetRunnerVar(string, string) error { return nil }
func (m *mockAsyncBridge) Sleep(time.Duration) error         { return nil }
func (m *mockAsyncBridge) WaitEvent(string, string, time.Duration) (map[string]any, bool, error) {
	return nil, false, nil
}
func (m *mockAsyncBridge) ListBindingTypes(kind commonpipeline.PipelineKind, mode commonpipeline.ExecutionMode) []string {
	return m.reg.AllowedTypes(kind, mode)
}
func (m *mockAsyncBridge) CallBinding(stepType string, args map[string]any, kind commonpipeline.PipelineKind, mode commonpipeline.ExecutionMode) (map[string]any, error) {
	exec, err := m.reg.GetAllowed(stepType, kind, mode)
	if err != nil {
		return nil, err
	}
	return exec.Execute(context.Background(), contract.StepSpec{ID: stepType, Type: stepType, Config: args}, &contract.StepState{})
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
	lastQueryInputs    map[string]any
	lastQuerySecrets   map[string]string
	lastCommandInputs  map[string]any
	lastCommandSecrets map[string]string
}

func (g *captureGate) Query(_ context.Context, req commonpipeline.ExecuteRequest) (*commonpipeline.ExecuteResult, error) {
	g.lastQueryInputs = req.Inputs
	g.lastQuerySecrets = req.Secrets
	return &commonpipeline.ExecuteResult{Status: commonpipeline.RunCompleted, Output: map[string]any{"ok": true}}, nil
}

func (g *captureGate) Command(_ context.Context, req commonpipeline.ExecuteRequest) (*commonpipeline.ExecuteResult, error) {
	g.lastCommandInputs = req.Inputs
	g.lastCommandSecrets = req.Secrets
	return &commonpipeline.ExecuteResult{RunID: "r-sub", Status: commonpipeline.RunCompleted, Output: map[string]any{"ok": true}}, nil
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
	if len(gate.lastQuerySecrets) != 0 {
		t.Fatalf("expected no runner secrets forwarded when secrets is omitted, got %#v", gate.lastQuerySecrets)
	}

	// Explicit secrets=["token"] forwards ONLY the allowlisted runner secret unchanged.
	qAllowPipe, err := pipeline.ParseStarlark("qa.star", `pipeline(name = "qa", kind = "query")
def guard(ctx, inputs):
    return True
def run(ctx, inputs):
    return ctx.query("child-q", {}, secrets = ["token"])
`)
	if err != nil {
		t.Fatalf("parse qa: %v", err)
	}
	if _, err := runner.RunSync(context.Background(), qAllowPipe, &contract.StepState{}, map[string]string{
		"token":        "tok-123",
		"approval_jwt": "jwt-456",
	}); err != nil {
		t.Fatalf("run qa: %v", err)
	}
	if len(gate.lastQuerySecrets) != 1 || gate.lastQuerySecrets["token"] != "tok-123" {
		t.Fatalf("expected original token forwarded unchanged, got %#v", gate.lastQuerySecrets)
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
	want := []commonpipeline.PipelineStage{
		{Name: "guard_first", Kind: commonpipeline.StageGuard},
		{Name: "run_first", Kind: commonpipeline.StageRun},
		{Name: "guard_second", Kind: commonpipeline.StageGuard},
		{Name: "run_second", Kind: commonpipeline.StageRun},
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
	if _, err := runner.RunSync(context.Background(), missingReturn, &contract.StepState{}, nil); !errors.Is(err, commonpipeline.ErrGuardDenied) {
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
	if _, err := runner.RunSync(context.Background(), assertFail, &contract.StepState{Inputs: map[string]any{"ok": false}}, nil); !errors.Is(err, commonpipeline.ErrGuardDenied) || !strings.Contains(err.Error(), "missing ok flag") {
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
	if _, err := runner.RunSync(context.Background(), guardMutate, &contract.StepState{}, nil); !errors.Is(err, commonpipeline.ErrGuardDenied) {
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

func TestSysStepsCapabilityFiltering(t *testing.T) {
	reg := pipeline.NewRegistry(
		&stubStep{stepType: "sys.list_pipelines", caps: contract.StepCapabilities{ReadOnly: true, Modes: contract.StepBoth}},
		&stubStep{stepType: "sys.emit_event", caps: contract.StepCapabilities{ReadOnly: false, Modes: contract.StepBoth}},
	)
	runner := &pipeline.SyncScriptRunner{Registry: reg}

	// 1. query pipeline CAN call env.sys.list_pipelines (even in guard) and CANNOT call env.sys.emit_event.
	qPipe, err := pipeline.ParseStarlark("qlist.star", `pipeline(name = "qlist", kind = "query", mode = "sync")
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
	qOut, err := runner.RunSync(context.Background(), qPipe, &contract.StepState{}, nil)
	if err != nil {
		t.Fatalf("run qlist: %v", err)
	}
	if qOut["called"] != "sys.list_pipelines" {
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
	if _, err := runner.RunSync(context.Background(), gEmitPipe, &contract.StepState{}, nil); !errors.Is(err, commonpipeline.ErrGuardDenied) {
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

type syncQueryDispatchGate struct {
	runner *pipeline.SyncScriptRunner
	child  *commonpipeline.Pipeline
}

func (g *syncQueryDispatchGate) Query(ctx context.Context, req commonpipeline.ExecuteRequest) (*commonpipeline.ExecuteResult, error) {
	out, err := g.runner.RunSync(ctx, g.child, &contract.StepState{Inputs: req.Inputs}, req.Secrets)
	if err != nil {
		return nil, err
	}
	return &commonpipeline.ExecuteResult{Status: commonpipeline.RunCompleted, Output: out}, nil
}

func (g *syncQueryDispatchGate) Command(context.Context, commonpipeline.ExecuteRequest) (*commonpipeline.ExecuteResult, error) {
	return nil, errors.New("unexpected command call")
}

func TestStarlarkNumericConversionsAndRoundTrip(t *testing.T) {
	runner := &pipeline.SyncScriptRunner{Registry: pipeline.NewRegistry()}
	inspectPipe, err := pipeline.ParseStarlark("num-inspect.star", `pipeline(name = "num-inspect", kind = "query", mode = "sync")
def guard(ctx, inputs):
    return True
def run(ctx, inputs):
    v = inputs["v"]
    return {"type": type(v), "str": str(v), "value": v}
`)
	if err != nil {
		t.Fatalf("parse inspect: %v", err)
	}

	bigOverMaxUint64, ok := new(big.Int).SetString("18446744073709551616", 10)
	if !ok {
		t.Fatal("failed to construct big.Int")
	}
	var nilBigInt *big.Int
	type u64Payload struct {
		ID uint64 `json:"id"`
	}

	cases := []struct {
		name      string
		in        any
		wantType  string
		wantStr   string
		wantValue any
	}{
		{
			name:      "uint64_max_int64_plus_one",
			in:        uint64(math.MaxInt64) + 1,
			wantType:  "int",
			wantStr:   "9223372036854775808",
			wantValue: uint64(math.MaxInt64) + 1,
		},
		{
			name:      "uint64_max",
			in:        uint64(math.MaxUint64),
			wantType:  "int",
			wantStr:   "18446744073709551615",
			wantValue: uint64(math.MaxUint64),
		},
		{
			name:      "uint_value",
			in:        uint(42),
			wantType:  "int",
			wantStr:   "42",
			wantValue: int64(42),
		},
		{
			name:      "uint32_value",
			in:        uint32(math.MaxUint32),
			wantType:  "int",
			wantStr:   "4294967295",
			wantValue: int64(math.MaxUint32),
		},
		{
			name:      "big_int_ptr",
			in:        new(big.Int).Set(bigOverMaxUint64),
			wantType:  "int",
			wantStr:   "18446744073709551616",
			wantValue: json.Number("18446744073709551616"),
		},
		{
			name:      "big_int_nil_ptr",
			in:        nilBigInt,
			wantType:  "NoneType",
			wantStr:   "None",
			wantValue: nil,
		},
		{
			name:      "big_int_value",
			in:        *bigOverMaxUint64,
			wantType:  "int",
			wantStr:   "18446744073709551616",
			wantValue: json.Number("18446744073709551616"),
		},
		{
			name:      "json_number_over_max_uint64",
			in:        json.Number("18446744073709551616"),
			wantType:  "int",
			wantStr:   "18446744073709551616",
			wantValue: json.Number("18446744073709551616"),
		},
		{
			name:      "json_number_below_min_int64",
			in:        json.Number("-9223372036854775809"),
			wantType:  "int",
			wantStr:   "-9223372036854775809",
			wantValue: json.Number("-9223372036854775809"),
		},
		{
			name:      "json_number_exact_decimal_int",
			in:        json.Number("9007199254740993.0"),
			wantType:  "int",
			wantStr:   "9007199254740993",
			wantValue: int64(9007199254740993),
		},
		{
			name:      "json_number_exact_sci_int_fits_int64",
			in:        json.Number("9.007199254740993e15"),
			wantType:  "int",
			wantStr:   "9007199254740993",
			wantValue: int64(9007199254740993),
		},
		{
			name:      "json_number_exact_sci_int_1e20",
			in:        json.Number("1e20"),
			wantType:  "int",
			wantStr:   "100000000000000000000",
			wantValue: json.Number("100000000000000000000"),
		},
		{
			name:      "json_number_exact_neg_exp_int",
			in:        json.Number("100e-2"),
			wantType:  "int",
			wantStr:   "1",
			wantValue: int64(1),
		},
		{
			name:      "json_number_zero_huge_exp",
			in:        json.Number("0e999999999999999999999"),
			wantType:  "int",
			wantStr:   "0",
			wantValue: int64(0),
		},
		{
			name:      "json_number_fractional_stays_float",
			in:        json.Number("1.5"),
			wantType:  "float",
			wantStr:   "1.5",
			wantValue: float64(1.5),
		},
		{
			name:      "json_number_small_sci_stays_float",
			in:        json.Number("1e-5"),
			wantType:  "float",
			wantStr:   "1e-05",
			wantValue: float64(1e-5),
		},
		{
			name:      "json_number_huge_exp_safe_fallback",
			in:        json.Number("1e999999999"),
			wantType:  "string",
			wantStr:   "1e999999999",
			wantValue: "1e999999999",
		},
		{
			name:      "json_number_fraction_syntax_rejected",
			in:        json.Number("4/2"),
			wantType:  "string",
			wantStr:   "4/2",
			wantValue: "4/2",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runner.RunSync(context.Background(), inspectPipe, &contract.StepState{
				Inputs: map[string]any{"v": tc.in},
			}, nil)
			if err != nil {
				t.Fatalf("run: %v", err)
			}
			if out["type"] != tc.wantType {
				t.Fatalf("type = %#v, want %q", out["type"], tc.wantType)
			}
			if out["str"] != tc.wantStr {
				t.Fatalf("str = %#v, want %q", out["str"], tc.wantStr)
			}
			if out["value"] != tc.wantValue {
				t.Fatalf("value = %T(%#v), want %T(%#v)", out["value"], out["value"], tc.wantValue, tc.wantValue)
			}
		})
	}

	t.Run("struct_fallback_preserves_uint64", func(t *testing.T) {
		out, err := runner.RunSync(context.Background(), inspectPipe, &contract.StepState{
			Inputs: map[string]any{"v": u64Payload{ID: uint64(math.MaxUint64)}},
		}, nil)
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		if out["type"] != "dict" {
			t.Fatalf("type = %#v, want dict", out["type"])
		}
		m, ok := out["value"].(map[string]any)
		if !ok {
			t.Fatalf("value = %T(%#v), want map[string]any", out["value"], out["value"])
		}
		if m["id"] != uint64(math.MaxUint64) {
			t.Fatalf("id = %T(%#v), want uint64(%d)", m["id"], m["id"], uint64(math.MaxUint64))
		}
	})

	t.Run("sync_sub_query_round_trip", func(t *testing.T) {
		parentPipe, err := pipeline.ParseStarlark("num-parent.star", `pipeline(name = "num-parent", kind = "query", mode = "sync")
def guard(ctx, inputs):
    return True
def run(ctx, inputs):
    return ctx.query("num-inspect", {"v": inputs["v"]})
`)
		if err != nil {
			t.Fatalf("parse parent: %v", err)
		}
		parentRunner := &pipeline.SyncScriptRunner{Registry: pipeline.NewRegistry()}
		parentRunner.SetGate(&syncQueryDispatchGate{runner: runner, child: inspectPipe})

		for _, tc := range []struct {
			name string
			in   any
			want any
			str  string
		}{
			{"uint64_max_int64_plus_1", uint64(math.MaxInt64) + 1, uint64(math.MaxInt64) + 1, "9223372036854775808"},
			{"uint64_max", uint64(math.MaxUint64), uint64(math.MaxUint64), "18446744073709551615"},
			{"beyond_uint64", json.Number("18446744073709551616"), json.Number("18446744073709551616"), "18446744073709551616"},
			{"sci_1e20", json.Number("1e20"), json.Number("100000000000000000000"), "100000000000000000000"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				out, err := parentRunner.RunSync(context.Background(), parentPipe, &contract.StepState{
					Inputs: map[string]any{"v": tc.in},
				}, nil)
				if err != nil {
					t.Fatalf("run parent: %v", err)
				}
				if out["type"] != "int" || out["str"] != tc.str {
					t.Fatalf("child saw type=%#v str=%#v, want int %q", out["type"], out["str"], tc.str)
				}
				if out["value"] != tc.want {
					t.Fatalf("value = %T(%#v), want %T(%#v)", out["value"], out["value"], tc.want, tc.want)
				}
			})
		}
	})
}
