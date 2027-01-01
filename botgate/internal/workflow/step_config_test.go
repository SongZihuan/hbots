package workflow

import (
	"encoding/json"
	"testing"

	"github.com/SongZihuan/hbots/botgate/internal/core"
)

func TestExecStepInPreservesStepConfigIntegers(t *testing.T) {
	in := execStepIn{
		Step: core.StepSpec{
			ID:   "auth.sign",
			Type: "auth.sign",
			Config: map[string]any{
				"external_id": int64(9007199254740993),
				"inputs":      map[string]any{"n": int64(9007199254740993)},
			},
		},
	}
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var got execStepIn
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if got.Step.Config["external_id"] != json.Number("9007199254740993") {
		t.Fatalf("external_id = %#v", got.Step.Config["external_id"])
	}
	inputs, ok := got.Step.Config["inputs"].(map[string]any)
	if !ok || inputs["n"] != json.Number("9007199254740993") {
		t.Fatalf("inputs = %#v", got.Step.Config["inputs"])
	}
}
