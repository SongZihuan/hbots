package contract

import (
	"bytes"
	"context"
	"encoding/json"
)

// CallFrame 表示引擎记录的单次祖先流水线调用帧。
// 流水线脚本与外部调用方无法通过输入或密钥伪造该数据。
type CallFrame struct {
	Pipeline string         `json:"pipeline"`
	Inputs   map[string]any `json:"inputs,omitempty"`
}

// UnmarshalJSON 反序列化调用帧并保留祖先输入中的大整数精度。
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

// callChainKey 是用于在 context.Context 中存取祖先调用链的私有键。
type callChainKey struct{}

// ContextWithCallChain 将引擎持有的祖先调用链拷贝并附加到 ctx。
func ContextWithCallChain(ctx context.Context, chain []CallFrame) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, callChainKey{}, cloneCallChain(chain))
}

// CallChainFromContext 返回 ctx 中保存的祖先调用链副本；若不存在则返回 nil。
func CallChainFromContext(ctx context.Context) []CallFrame {
	if ctx == nil {
		return nil
	}
	chain, _ := ctx.Value(callChainKey{}).([]CallFrame)
	return cloneCallChain(chain)
}

// AppendCallFrame 返回附加当前流水线调用帧后的新调用链副本。
func AppendCallFrame(chain []CallFrame, pipeline string, inputs map[string]any) []CallFrame {
	out := cloneCallChain(chain)
	return append(out, CallFrame{Pipeline: pipeline, Inputs: cloneInputs(inputs)})
}

// cloneCallChain 深拷贝调用链切片及其各帧输入映射。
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

// cloneInputs 浅拷贝输入参数映射。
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
