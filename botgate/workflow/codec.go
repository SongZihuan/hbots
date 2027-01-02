package workflow

import (
	"bytes"
	"encoding/json"

	"github.com/SongZihuan/hbots/botgate/common/callctx"
	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	"github.com/SongZihuan/hbots/contract"
)

// --- 持久化工作流输入编解码 ---

// exactJSONMap 是使用 json.Decoder.UseNumber 反序列化的映射类型，用于保留数字精度。
type exactJSONMap map[string]any

// UnmarshalJSON 将 JSON 对象解码为保留 json.Number 精度的映射。
func (m *exactJSONMap) UnmarshalJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var out map[string]any
	if err := dec.Decode(&out); err != nil {
		return err
	}
	*m = out
	return nil
}

// workflowInput 是持久化工作流实例的序列化输入载荷。
type workflowInput struct {
	RunID        string                         `json:"run_id"`
	PipelineName string                         `json:"pipeline_name"`
	Kind         commonpipeline.PipelineKind    `json:"kind"`
	Mode         commonpipeline.ExecutionMode   `json:"mode"`
	FileName     string                         `json:"file_name"`
	Script       string                         `json:"script"`
	Stages       []commonpipeline.PipelineStage `json:"stages,omitempty"`
	StartStage   int                            `json:"start_stage,omitempty"`
	Inputs       exactJSONMap                   `json:"inputs"`
	RunVars      map[string]string              `json:"run_vars,omitempty"`
	RunSecrets   map[string]string              `json:"run_secrets,omitempty"`
	Budget       *callctx.Snapshot              `json:"budget,omitempty"`
	CallChain    []contract.CallFrame           `json:"call_chain,omitempty"`
}
