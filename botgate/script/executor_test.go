package script_test

import (
	"errors"
	"strings"
	"testing"

	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	"github.com/SongZihuan/hbots/botgate/script"
)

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
