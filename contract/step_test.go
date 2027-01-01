package contract

import (
	"context"
	"encoding/json"
	"testing"
)

func TestStepCapabilitiesAllows(t *testing.T) {
	t.Parallel()

	readBoth := StepCapabilities{ReadOnly: true, Modes: StepBoth}
	if !readBoth.Allows(KindQuery, ModeSync) || !readBoth.Allows(KindCommand, ModeAsync) {
		t.Fatal("read-only StepBoth should allow query sync and command async")
	}

	writeSync := StepCapabilities{ReadOnly: false, Modes: StepSync}
	if writeSync.Allows(KindQuery, ModeSync) {
		t.Fatal("mutating step must not run in query pipelines")
	}
	if !writeSync.Allows(KindCommand, ModeSync) {
		t.Fatal("sync mutating step should run in sync commands")
	}
	if writeSync.Allows(KindCommand, ModeAsync) {
		t.Fatal("sync-only step must not run in async commands")
	}

	zeroModes := StepCapabilities{ReadOnly: true}
	if !zeroModes.Allows(KindQuery, ModeSync) || !zeroModes.Allows(KindCommand, ModeAsync) {
		t.Fatal("zero Modes should default to StepBoth")
	}
	if readBoth.Allows(KindCommand, ExecutionMode("other")) {
		t.Fatal("unknown mode must be rejected")
	}
}

func TestStepSpecUnmarshalPreservesLargeIntegers(t *testing.T) {
	t.Parallel()

	var spec StepSpec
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

	var empty StepSpec
	if err := json.Unmarshal([]byte(`{"id":"auth.me","type":"auth.me"}`), &empty); err != nil {
		t.Fatalf("empty config: %v", err)
	}
	if empty.Config != nil {
		t.Fatalf("missing config = %#v", empty.Config)
	}
}

func TestCapabilitiesOfDefaultsAndProvider(t *testing.T) {
	t.Parallel()

	got := CapabilitiesOf(plainStep{})
	if got.ReadOnly || got.Modes != StepBoth {
		t.Fatalf("default capabilities = %+v", got)
	}

	got = CapabilitiesOf(capableStep{caps: StepCapabilities{ReadOnly: true}})
	if !got.ReadOnly || got.Modes != StepBoth {
		t.Fatalf("provider capabilities = %+v", got)
	}
}

type plainStep struct{}

func (plainStep) Type() string { return "plain" }

func (plainStep) Execute(context.Context, StepSpec, *StepState) (map[string]any, error) {
	return nil, nil
}

type capableStep struct {
	caps StepCapabilities
}

func (capableStep) Type() string { return "read" }

func (capableStep) Execute(context.Context, StepSpec, *StepState) (map[string]any, error) {
	return nil, nil
}

func (s capableStep) Capabilities() StepCapabilities { return s.caps }
