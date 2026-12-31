package contract

import (
	"bytes"
	"context"
	"encoding/json"
)

// CallFrame is one ancestor invocation recorded by the engine.
// Pipelines and callers cannot supply this data through inputs or secrets.
type CallFrame struct {
	Pipeline string         `json:"pipeline"`
	Inputs   map[string]any `json:"inputs,omitempty"`
}

// UnmarshalJSON preserves integer precision in ancestor inputs.
func (f *CallFrame) UnmarshalJSON(data []byte) error {
	var raw struct {
		Pipeline string          `json:"pipeline"`
		Inputs   json.RawMessage `json:"inputs"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	f.Pipeline = raw.Pipeline
	if len(raw.Inputs) == 0 || string(raw.Inputs) == "null" {
		f.Inputs = nil
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw.Inputs))
	dec.UseNumber()
	return dec.Decode(&f.Inputs)
}

type callChainKey struct{}

// ContextWithCallChain attaches an engine-owned ancestor chain to ctx.
func ContextWithCallChain(ctx context.Context, chain []CallFrame) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, callChainKey{}, cloneCallChain(chain))
}

// CallChainFromContext returns the engine-owned ancestor chain, or nil.
func CallChainFromContext(ctx context.Context) []CallFrame {
	if ctx == nil {
		return nil
	}
	chain, _ := ctx.Value(callChainKey{}).([]CallFrame)
	return cloneCallChain(chain)
}

// AppendCallFrame returns a new chain with the current pipeline invocation appended.
func AppendCallFrame(chain []CallFrame, pipeline string, inputs map[string]any) []CallFrame {
	out := cloneCallChain(chain)
	return append(out, CallFrame{Pipeline: pipeline, Inputs: cloneInputs(inputs)})
}

func cloneCallChain(chain []CallFrame) []CallFrame {
	if len(chain) == 0 {
		return nil
	}
	out := make([]CallFrame, len(chain))
	for i, frame := range chain {
		out[i] = CallFrame{Pipeline: frame.Pipeline, Inputs: cloneInputs(frame.Inputs)}
	}
	return out
}

func cloneInputs(inputs map[string]any) map[string]any {
	if len(inputs) == 0 {
		return nil
	}
	out := make(map[string]any, len(inputs))
	for key, value := range inputs {
		out[key] = value
	}
	return out
}
