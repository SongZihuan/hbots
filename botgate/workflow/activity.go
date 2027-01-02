package workflow

import (
	"context"
	"fmt"
	"log"

	"github.com/SongZihuan/hbots/botgate/common/callctx"
	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	"github.com/SongZihuan/hbots/botgate/common/value"
	"github.com/SongZihuan/hbots/contract"
)

// --- 确定性工作流 Activity ---

type logIn struct {
	PipelineName string `json:"pipeline_name"`
	RunID        string `json:"run_id"`
	Message      string `json:"message"`
}

func (r *Runner) actLog(_ context.Context, in logIn) (bool, error) {
	log.Printf("[pipeline:%s run:%s] %s", in.PipelineName, in.RunID, in.Message)
	return true, nil
}

type getVarIn struct {
	Namespace string `json:"namespace"`
	Key       string `json:"key"`
}

func (r *Runner) actGetVar(ctx context.Context, in getVarIn) (string, error) {
	if r.vars == nil {
		return "", fmt.Errorf("var provider not configured")
	}
	return r.vars.Get(ctx, in.Namespace, in.Key)
}

type registerEventWatchIn struct {
	RunID     string `json:"run_id"`
	EventName string `json:"event_name"`
	MatchKey  string `json:"match_key"`
}

func (r *Runner) actRegisterEventWatch(ctx context.Context, in registerEventWatchIn) (bool, error) {
	if err := r.registerEventWatch(ctx, in.RunID, in.EventName, in.MatchKey); err != nil {
		return false, err
	}
	_ = r.store.UpdateRunStatus(ctx, in.RunID, commonpipeline.RunWaiting, "")
	return true, nil
}

func (r *Runner) actClearEventWatch(ctx context.Context, runID string) (bool, error) {
	return true, r.deleteEventWatch(ctx, runID)
}

type updateRunStatusIn struct {
	RunID  string                   `json:"run_id"`
	Status commonpipeline.RunStatus `json:"status"`
	ErrMsg string                   `json:"err_msg"`
}

func (r *Runner) actUpdateRunStatus(ctx context.Context, in updateRunStatusIn) (bool, error) {
	return true, r.store.UpdateRunStatus(ctx, in.RunID, in.Status, in.ErrMsg)
}

type execStepIn struct {
	RunID        string                       `json:"run_id"`
	PipelineName string                       `json:"pipeline_name"`
	Kind         commonpipeline.PipelineKind  `json:"kind"`
	Mode         commonpipeline.ExecutionMode `json:"mode"`
	Inputs       exactJSONMap                 `json:"inputs"`
	Budget       *callctx.Snapshot            `json:"budget,omitempty"`
	CallChain    []contract.CallFrame         `json:"call_chain,omitempty"`
	RunVars      map[string]string            `json:"run_vars,omitempty"`
	RunSecrets   map[string]string            `json:"run_secrets,omitempty"`
	Stage        string                       `json:"stage,omitempty"`
	Step         contract.StepSpec            `json:"step"`
}

type execStepOut struct {
	Output          map[string]any    `json:"output,omitempty"`
	RunVarsDelta    map[string]string `json:"run_vars_delta,omitempty"`
	RunSecretsDelta map[string]string `json:"run_secrets_delta,omitempty"`
}

func (r *Runner) actExecuteStep(ctx context.Context, in execStepIn) (execStepOut, error) {
	if in.Budget != nil {
		ctx = callctx.WithBudget(ctx, callctx.FromSnapshot(in.Budget))
	}
	ctx = contract.ContextWithCallChain(ctx, in.CallChain)
	kind := in.Kind
	if kind == "" {
		kind = commonpipeline.KindCommand
	}
	mode := in.Mode
	if mode == "" {
		mode = commonpipeline.ModeAsync
	}
	exec, err := r.registry.GetAllowed(in.Step.Type, kind, mode)
	if err != nil {
		log.Printf("[workflow] run=%s pipeline=%s step=%s failed: %v", in.RunID, in.PipelineName, in.Step.ID, err)
		return execStepOut{}, err
	}

	runVars := value.NewRunScoped(r.vars, in.RunVars)
	runSecrets := value.NewRunScoped(r.secrets, in.RunSecrets)
	var varsDelta, secretsDelta map[string]string
	actorID := in.RunVars["actor_id"]
	sys := value.SysValues(in.RunID, in.PipelineName, in.Stage, actorID)
	state := &contract.StepState{
		Run:     &contract.RunMeta{ID: in.RunID, PipelineName: in.PipelineName, ActorID: actorID, Inputs: map[string]any(in.Inputs)},
		Inputs:  map[string]any(in.Inputs),
		Vars:    value.AttachSys(runVars, sys),
		Secrets: runSecrets,
		SetRunVar: func(k, v string) {
			runVars.Set(k, v)
			if varsDelta == nil {
				varsDelta = map[string]string{}
			}
			varsDelta[k] = v
		},
		SetRunSecret: func(k, v string) {
			runSecrets.Set(k, v)
			if secretsDelta == nil {
				secretsDelta = map[string]string{}
			}
			secretsDelta[k] = v
		},
	}
	out, err := exec.Execute(ctx, in.Step, value.ScopeStepState(state, exec, in.Step, sys))
	if err != nil {
		log.Printf("[workflow] run=%s pipeline=%s step=%s failed: %v", in.RunID, in.PipelineName, in.Step.ID, err)
		return execStepOut{}, err
	}
	return execStepOut{
		Output:          out,
		RunVarsDelta:    varsDelta,
		RunSecretsDelta: secretsDelta,
	}, nil
}

func copyStringMap(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

type subPipelineIn struct {
	PipelineName string               `json:"pipeline_name"`
	Inputs       exactJSONMap         `json:"inputs"`
	Secrets      map[string]string    `json:"secrets,omitempty"`
	Budget       *callctx.Snapshot    `json:"budget,omitempty"`
	CallChain    []contract.CallFrame `json:"call_chain,omitempty"`
}

func (r *Runner) actQueryPipeline(ctx context.Context, in subPipelineIn) (map[string]any, error) {
	if r.gate == nil {
		return nil, fmt.Errorf("ctx.query: gate not configured")
	}
	if in.Budget != nil {
		ctx = callctx.WithBudget(ctx, callctx.FromSnapshot(in.Budget))
	}
	ctx = contract.ContextWithCallChain(ctx, in.CallChain)
	res, err := r.gate.Query(ctx, commonpipeline.ExecuteRequest{
		PipelineName: in.PipelineName,
		Inputs:       map[string]any(in.Inputs),
		Secrets:      in.Secrets,
	})
	if err != nil {
		return nil, err
	}
	if res == nil || res.Output == nil {
		return map[string]any{}, nil
	}
	return res.Output, nil
}

func (r *Runner) actCommandPipeline(ctx context.Context, in subPipelineIn) (map[string]any, error) {
	if r.gate == nil {
		return nil, fmt.Errorf("ctx.command: gate not configured")
	}
	if in.Budget != nil {
		ctx = callctx.WithBudget(ctx, callctx.FromSnapshot(in.Budget))
	}
	ctx = contract.ContextWithCallChain(ctx, in.CallChain)
	res, err := r.gate.Command(ctx, commonpipeline.ExecuteRequest{
		PipelineName: in.PipelineName,
		Inputs:       map[string]any(in.Inputs),
		Secrets:      in.Secrets,
	})
	if err != nil {
		return nil, err
	}
	out := map[string]any{
		"run_id": res.RunID,
		"status": string(res.Status),
	}
	if res.Output != nil {
		out["output"] = res.Output
	}
	return out, nil
}
