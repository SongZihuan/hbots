package workflow

import (
	"bytes"
	"encoding/json"

	"github.com/SongZihuan/hbots/botgate/common/callctx"
	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	"github.com/SongZihuan/hbots/contract"
)

// --- 持久化工作流输入编解码 ---

type exactJSONMap map[string]any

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
