package contract_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/SongZihuan/hbots/contract"
)

func TestStepCapabilitiesAllows(t *testing.T) {
	t.Parallel()

	readBoth := contract.StepCapabilities{ReadOnly: true, Modes: contract.StepBoth}
	if !readBoth.Allows(contract.KindQuery, contract.ModeSync) || !readBoth.Allows(contract.KindCommand, contract.ModeAsync) {
		t.Fatal("read-only StepBoth should allow query sync and command async")
	}

	writeSync := contract.StepCapabilities{ReadOnly: false, Modes: contract.StepSync}
	if writeSync.Allows(contract.KindQuery, contract.ModeSync) {
		t.Fatal("mutating step must not run in query pipelines")
	}
	if !writeSync.Allows(contract.KindCommand, contract.ModeSync) {
		t.Fatal("sync mutating step should run in sync commands")
	}
	if writeSync.Allows(contract.KindCommand, contract.ModeAsync) {
		t.Fatal("sync-only step must not run in async commands")
	}

	zeroModes := contract.StepCapabilities{ReadOnly: true}
	if !zeroModes.Allows(contract.KindQuery, contract.ModeSync) || !zeroModes.Allows(contract.KindCommand, contract.ModeAsync) {
		t.Fatal("zero Modes should default to StepBoth")
	}
	if readBoth.Allows(contract.KindCommand, contract.ExecutionMode("other")) {
		t.Fatal("unknown mode must be rejected")
	}
}

func TestStepSpecUnmarshalPreservesLargeIntegers(t *testing.T) {
	t.Parallel()

	var spec contract.StepSpec
	if err := json.Unmarshal([]byte(`{"id":"auth.sign","type":"auth.sign","config":{"external_id":9007199254740993,"inputs":{"n":9007199254740993}}}`), &spec); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if spec.Config["external_id"] != json.Number("9007199254740993") {
		t.Fatalf("external_id = %#v", spec.Config["external_id"])
	}
	inputs, ok := spec.Config["inputs"].(map[string]any)
	if !ok || inputs["n"] != json.Number("9007199254740993") {
		t.Fatalf("inputs = %#v", spec.Config["inputs"])
	}

	var empty contract.StepSpec
	if err := json.Unmarshal([]byte(`{"id":"auth.me","type":"auth.me"}`), &empty); err != nil {
		t.Fatalf("empty config: %v", err)
	}
	if empty.Config != nil {
		t.Fatalf("missing config = %#v", empty.Config)
	}
}

func TestCapabilitiesOfDefaultsAndProvider(t *testing.T) {
	t.Parallel()

	got := contract.CapabilitiesOf(plainStep{})
	if got.ReadOnly || got.Modes != contract.StepBoth {
		t.Fatalf("default capabilities = %+v", got)
	}

	got = contract.CapabilitiesOf(capableStep{caps: contract.StepCapabilities{ReadOnly: true}})
	if !got.ReadOnly || got.Modes != contract.StepBoth {
		t.Fatalf("provider capabilities = %+v", got)
	}
}

type plainStep struct{}

func (plainStep) Type() string { return "plain" }

func (plainStep) Execute(context.Context, contract.StepSpec, *contract.StepState) (map[string]any, error) {
	return nil, nil
}

type capableStep struct {
	caps contract.StepCapabilities
}

func (capableStep) Type() string { return "read" }

func (capableStep) Execute(context.Context, contract.StepSpec, *contract.StepState) (map[string]any, error) {
	return nil, nil
}

func (s capableStep) Capabilities() contract.StepCapabilities { return s.caps }
