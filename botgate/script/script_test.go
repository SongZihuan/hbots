package script_test

import (
	"encoding/json"
	"errors"
	"math"
	"math/big"
	"strings"
	"testing"
	"time"

	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	commonruntime "github.com/SongZihuan/hbots/botgate/common/runtime"
	"github.com/SongZihuan/hbots/botgate/script"
)

type stubRuntime struct {
	runID         string
	pipelineName  string
	stageName     string
	kind          commonpipeline.PipelineKind
	mode          commonpipeline.ExecutionMode
	allowedTypes  []string
	runnerSecrets map[string]string
	runnerVars    map[string]string

	lastBindingType string
	lastQueryName   string
	lastQueryInputs map[string]any
	lastQuerySec    map[string]string
	lastCmdName     string
	lastCmdInputs   map[string]any
	lastCmdSec      map[string]string
}

func newStubRuntime(p *commonpipeline.Pipeline) *stubRuntime {
	return &stubRuntime{
		runID:         "run-1",
		pipelineName:  p.Name,
		kind:          p.Kind,
		mode:          p.Mode,
		runnerSecrets: map[string]string{},
		runnerVars:    map[string]string{},
	}
}

func (s *stubRuntime) RunID() string        { return s.runID }
func (s *stubRuntime) PipelineName() string { return s.pipelineName }
func (s *stubRuntime) StageName() string    { return s.stageName }
func (s *stubRuntime) PipelineKind() commonpipeline.PipelineKind {
	if s.kind != "" {
		return s.kind
	}
	return commonpipeline.KindQuery
}
func (s *stubRuntime) ExecutionMode() commonpipeline.ExecutionMode {
	if s.mode != "" {
		return s.mode
	}
	return commonpipeline.ModeSync
}
func (s *stubRuntime) Log(string) error { return nil }
func (s *stubRuntime) GetVar(ns, key string) (string, error) {
	if ns == "runner" {
		if v, ok := s.runnerVars[key]; ok {
			return v, nil
		}
	}
	return "", errors.New("var not set")
}
func (s *stubRuntime) SetRunnerVar(key, val string) error {
	s.runnerVars[key] = val
	return nil
}
func (s *stubRuntime) CallBinding(stepType string, _ map[string]any, _ commonpipeline.PipelineKind, _ commonpipeline.ExecutionMode) (map[string]any, error) {
	s.lastBindingType = stepType
	return map[string]any{"called": stepType}, nil
}
func (s *stubRuntime) Query(name string, inputs map[string]any, secrets map[string]string) (map[string]any, error) {
	s.lastQueryName = name
	s.lastQueryInputs = inputs
	s.lastQuerySec = secrets
	return map[string]any{"ok": true}, nil
}
func (s *stubRuntime) Command(name string, inputs map[string]any, secrets map[string]string) (map[string]any, error) {
	s.lastCmdName = name
	s.lastCmdInputs = inputs
	s.lastCmdSec = secrets
	return map[string]any{"run_id": "r-sub", "status": "completed"}, nil
}
func (s *stubRuntime) FilterRunnerSecrets(keys []string) map[string]string {
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		if v, ok := s.runnerSecrets[k]; ok {
			out[k] = v
		}
	}
	return out
}
func (s *stubRuntime) Sleep(time.Duration) error { return nil }
func (s *stubRuntime) WaitEvent(string, string, time.Duration) (map[string]any, bool, error) {
	return nil, false, nil
}
func (s *stubRuntime) ListBindingTypes(commonpipeline.PipelineKind, commonpipeline.ExecutionMode) []string {
	return s.allowedTypes
}

var _ commonruntime.Runtime = (*stubRuntime)(nil)

func runSingle(p *commonpipeline.Pipeline, stageName string, kind commonpipeline.StageKind, inputs map[string]any, rt commonruntime.Runtime) (map[string]any, error) {
	res, err := script.RunStarlarkStage(p, commonpipeline.PipelineStage{Name: stageName, Kind: kind}, inputs, rt)
	if err != nil {
		return nil, err
	}
	return res.Output, nil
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
			p, err := script.ParseStarlark(tc.name+".star", tc.script)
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
	p, err := script.ParseStarlark("inspect.star", `pipeline(name = "inspect", kind = "query")
def guard(ctx, inputs):
    return True
def run(ctx, inputs):
    return {"attrs": dir(ctx)}
`)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	out, err := runSingle(p, "run", commonpipeline.StageRun, nil, newStubRuntime(p))
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	attrs, _ := out["attrs"].([]any)
	for _, a := range attrs {
		if a == "sleep" || a == "wait_event" || a == "caller_id" {
			t.Fatalf("sync query ctx must not expose %q in dir(ctx): %v", a, attrs)
		}
	}

	p2, err := script.ParseStarlark("bad-sync.star", `pipeline(name = "bad-sync", kind = "command", mode = "sync")
def guard(ctx, inputs):
    return True
def run(ctx, inputs):
    ctx.wait_event(event = "x")
    return {}
`)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	_, err = runSingle(p2, "run", commonpipeline.StageRun, nil, newStubRuntime(p2))
	if err == nil || !strings.Contains(err.Error(), "has no .wait_event") {
		t.Fatalf("expected missing .wait_event attribute error, got %v", err)
	}
}

func TestEnvExposesOnlyListedBindings(t *testing.T) {
	p, err := script.ParseStarlark("q-check.star", `pipeline(name = "q-check", kind = "query")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    res = env.demo.read()
    return {"ops": dir(env.demo), "res": res}
`)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	rt := newStubRuntime(p)
	rt.allowedTypes = []string{"demo.read"}
	out, err := runSingle(p, "run", commonpipeline.StageRun, nil, rt)
	if err != nil {
		t.Fatalf("run query: %v", err)
	}
	ops, _ := out["ops"].([]any)
	if len(ops) != 1 || ops[0] != "read" || rt.lastBindingType != "demo.read" {
		t.Fatalf("unexpected env exposure: ops=%v last=%q", ops, rt.lastBindingType)
	}
}

func TestRunStarlarkStageGuardReturnsAllowedAndAssertWrapsErrGuardDenied(t *testing.T) {
	p, err := script.ParseStarlark("g.star", `pipeline(name = "g", kind = "command", mode = "sync")
def guard_allow(ctx, inputs):
    return True
def run_allow(ctx, inputs):
    return {"ok": True}
def guard_none(ctx, inputs):
    x = 1
def run_none(ctx, inputs):
    return {}
def guard_assert(ctx, inputs):
    ctx.assert(False, "nope")
    return True
def run_assert(ctx, inputs):
    return {}
`)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	rt := newStubRuntime(p)

	res, err := script.RunStarlarkStage(p, commonpipeline.PipelineStage{Name: "guard_allow", Kind: commonpipeline.StageGuard}, nil, rt)
	if err != nil || !res.Allowed || res.ReturnType != "bool" {
		t.Fatalf("guard_allow: res=%+v err=%v", res, err)
	}

	res, err = script.RunStarlarkStage(p, commonpipeline.PipelineStage{Name: "guard_none", Kind: commonpipeline.StageGuard}, nil, rt)
	if err != nil || res.Allowed || res.ReturnType != "NoneType" {
		t.Fatalf("guard_none: res=%+v err=%v", res, err)
	}

	_, err = script.RunStarlarkStage(p, commonpipeline.PipelineStage{Name: "guard_assert", Kind: commonpipeline.StageGuard}, nil, rt)
	if !errors.Is(err, commonpipeline.ErrGuardDenied) || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("expected errors.Is(ErrGuardDenied) with reason nope, got %v", err)
	}
}

func TestParseStarlarkCallLimits(t *testing.T) {
	p, err := script.ParseStarlark("lim.star", `pipeline(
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

	if _, err := script.ParseStarlark("bad.star", `pipeline(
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
	qPipe, err := script.ParseStarlark("q.star", `pipeline(name = "q", kind = "query")
def guard(ctx, inputs):
    return True
def run(ctx, inputs):
    res = ctx.query("child-q", {"tok": ctx.secret("API_KEY")})
    return {"attrs": dir(ctx), "res": res}
`)
	if err != nil {
		t.Fatalf("parse q: %v", err)
	}
	qRT := newStubRuntime(qPipe)
	qRT.runnerSecrets = map[string]string{"token": "tok-123"}
	out, err := runSingle(qPipe, "run", commonpipeline.StageRun, nil, qRT)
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
	if got, _ := qRT.lastQueryInputs["tok"].(string); got != "<secret:API_KEY>" {
		t.Fatalf("expected redacted secret in ctx.query inputs, got %q", got)
	}
	if len(qRT.lastQuerySec) != 0 {
		t.Fatalf("expected no runner secrets forwarded when secrets is omitted, got %#v", qRT.lastQuerySec)
	}

	qAllowPipe, err := script.ParseStarlark("qa.star", `pipeline(name = "qa", kind = "query")
def guard(ctx, inputs):
    return True
def run(ctx, inputs):
    return ctx.query("child-q", {}, secrets = ["token"])
`)
	if err != nil {
		t.Fatalf("parse qa: %v", err)
	}
	qaRT := newStubRuntime(qAllowPipe)
	qaRT.runnerSecrets = map[string]string{"token": "tok-123", "approval_jwt": "jwt-456"}
	if _, err := runSingle(qAllowPipe, "run", commonpipeline.StageRun, nil, qaRT); err != nil {
		t.Fatalf("run qa: %v", err)
	}
	if len(qaRT.lastQuerySec) != 1 || qaRT.lastQuerySec["token"] != "tok-123" {
		t.Fatalf("expected original token forwarded unchanged, got %#v", qaRT.lastQuerySec)
	}

	cPipe, err := script.ParseStarlark("c.star", `pipeline(name = "c", kind = "command", mode = "sync")
def guard(ctx, inputs):
    return True
def run(ctx, inputs):
    return ctx.command("child-c", {"tok": ctx.secret("API_KEY")}, secrets = ["approval_jwt"])
`)
	if err != nil {
		t.Fatalf("parse c: %v", err)
	}
	cRT := newStubRuntime(cPipe)
	cRT.runnerSecrets = map[string]string{"token": "tok-123", "approval_jwt": "jwt-456"}
	cOut, err := runSingle(cPipe, "run", commonpipeline.StageRun, nil, cRT)
	if err != nil {
		t.Fatalf("run c: %v", err)
	}
	if cOut["run_id"] != "r-sub" || cOut["status"] != "completed" {
		t.Fatalf("unexpected ctx.command result: %#v", cOut)
	}
	if len(cRT.lastCmdSec) != 1 || cRT.lastCmdSec["approval_jwt"] != "jwt-456" {
		t.Fatalf("expected only approval_jwt forwarded, got %#v", cRT.lastCmdSec)
	}

	cEmptyPipe, _ := script.ParseStarlark("ce.star", `pipeline(name = "ce", kind = "command", mode = "sync")
def guard(ctx, inputs):
    return True
def run(ctx, inputs):
    return ctx.command("child-c", {}, secrets = [])
`)
	ceRT := newStubRuntime(cEmptyPipe)
	ceRT.runnerSecrets = map[string]string{"token": "tok-123"}
	if _, err := runSingle(cEmptyPipe, "run", commonpipeline.StageRun, nil, ceRT); err != nil {
		t.Fatalf("run ce: %v", err)
	}
	if len(ceRT.lastCmdSec) != 0 {
		t.Fatalf("expected empty secrets when secrets=[], got %#v", ceRT.lastCmdSec)
	}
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
			if _, err := script.ParseStarlark(tc.name+".star", tc.src); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
			}
		})
	}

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
	p, err := script.ParseStarlark("multi.star", validSrc)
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

func TestParseStarlarkDescription(t *testing.T) {
	withDesc, err := script.ParseStarlark("desc.star", `pipeline(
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

	withoutDesc, err := script.ParseStarlark("nodesc.star", `pipeline(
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

func TestStarlarkJSONModule(t *testing.T) {
	p, err := script.ParseStarlark("json-demo.star", `pipeline(name = "json-demo", kind = "query", mode = "sync")
def guard(ctx, inputs):
    return True
def run(ctx, inputs):
    parsed = json.decode(inputs["raw"])
    return {"sha": parsed["head"]["sha"], "encoded": json.encode({"ok": True})}
`)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	out, err := runSingle(p, "run", commonpipeline.StageRun, map[string]any{"raw": `{"head":{"sha":"abc123"}}`}, newStubRuntime(p))
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if out["sha"] != "abc123" || out["encoded"] != `{"ok":true}` {
		t.Fatalf("unexpected output: %#v", out)
	}
}

func TestStarlarkNumericConversionsAndRoundTrip(t *testing.T) {
	inspectPipe, err := script.ParseStarlark("num-inspect.star", `pipeline(name = "num-inspect", kind = "query", mode = "sync")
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

	rt := newStubRuntime(inspectPipe)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runSingle(inspectPipe, "run", commonpipeline.StageRun, map[string]any{"v": tc.in}, rt)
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
		out, err := runSingle(inspectPipe, "run", commonpipeline.StageRun, map[string]any{"v": u64Payload{ID: uint64(math.MaxUint64)}}, rt)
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
}
