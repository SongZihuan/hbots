package contract

import (
	"context"
	"testing"
)

func TestCallChainContextIsCopied(t *testing.T) {
	inputs := map[string]any{"n": 1}
	ctx := ContextWithCallChain(context.Background(), []CallFrame{{Pipeline: "parent", Inputs: inputs}})
	inputs["n"] = 2

	got := CallChainFromContext(ctx)
	if len(got) != 1 || got[0].Pipeline != "parent" || got[0].Inputs["n"] != 1 {
		t.Fatalf("chain = %#v", got)
	}
	got[0].Inputs["n"] = 3
	again := CallChainFromContext(ctx)
	if again[0].Inputs["n"] != 1 {
		t.Fatalf("stored chain mutated: %#v", again)
	}

	next := AppendCallFrame(again, "child", map[string]any{"n": 4})
	if len(next) != 2 || next[1].Pipeline != "child" || len(CallChainFromContext(ctx)) != 1 {
		t.Fatalf("append = %#v", next)
	}
}
