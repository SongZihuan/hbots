package script_test

import (
	"testing"

	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	"github.com/SongZihuan/hbots/botgate/script"
)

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
