package script

import (
	"fmt"
	"strings"
	"time"

	starlarkjson "go.starlark.net/lib/json"
	"go.starlark.net/starlark"
	"go.starlark.net/syntax"

	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	commonscript "github.com/SongZihuan/hbots/botgate/common/script"
	"github.com/SongZihuan/hbots/botgate/common/value"
)

// RunStarlark 按源码顺序使用 bridge 执行已解析 Starlark 流水线的全部阶段。
func RunStarlark(p *commonpipeline.Pipeline, inputs map[string]any, bridge commonscript.HostBridge) (map[string]any, error) {
	stages := resolveStages(p)
	return RunStarlarkStages(p, inputs, bridge, 0, len(stages))
}

// RunStarlarkStages 按顺序执行流水线的 [startIdx, endIdx) 阶段区间。
// guard 阶段会自动将 bridge 收紧为只读同步模式，要求显式 return True（默认拒绝），并输出审计日志。
func RunStarlarkStages(p *commonpipeline.Pipeline, inputs map[string]any, bridge commonscript.HostBridge, startIdx, endIdx int) (map[string]any, error) {
	stages := resolveStages(p)
	if startIdx < 0 {
		startIdx = 0
	}
	if endIdx > len(stages) {
		endIdx = len(stages)
	}
	if startIdx >= endIdx {
		return map[string]any{}, nil
	}

	noopPipeline := starlark.NewBuiltin("pipeline", func(_ *starlark.Thread, _ *starlark.Builtin, _ starlark.Tuple, _ []starlark.Tuple) (starlark.Value, error) {
		return starlark.None, nil
	})

	fileName := p.FileName
	if fileName == "" {
		fileName = p.Name + ".star"
	}

	thread := &starlark.Thread{
		Name: "run:" + p.Name,
		Print: func(_ *starlark.Thread, msg string) {
			_ = bridge.Log(msg)
		},
	}
	predeclared := starlark.StringDict{
		"pipeline": noopPipeline,
		"json":     starlarkjson.Module,
	}

	globals, err := starlark.ExecFileOptions(&syntax.FileOptions{}, thread, fileName, p.Script, predeclared)
	if err != nil {
		return nil, fmt.Errorf("load starlark %s: %w", fileName, err)
	}

	inputsVal, err := goToStarlark(inputs)
	if err != nil {
		return nil, fmt.Errorf("convert inputs: %w", err)
	}

	var lastOut map[string]any
	for i := startIdx; i < endIdx; i++ {
		st := stages[i]
		fn, ok := globals[st.Name].(starlark.Callable)
		if !ok {
			return nil, fmt.Errorf("%s: missing stage function %q", fileName, st.Name)
		}

		sb := &stageBridge{
			parent:    bridge,
			stageName: st.Name,
			isGuard:   st.Kind == commonpipeline.StageGuard,
		}
		ctxObj := &starCtx{bridge: sb}
		envObj := &starEnv{bridge: sb}

		callArgs := starlark.Tuple{ctxObj, inputsVal, envObj}
		if sfn, ok := fn.(*starlark.Function); ok && !sfn.HasVarargs() && sfn.NumParams() == 2 {
			callArgs = starlark.Tuple{ctxObj, inputsVal}
		}

		retVal, err := starlark.Call(thread, fn, callArgs, nil)
		if st.Kind == commonpipeline.StageGuard {
			actor, _ := bridge.GetVar(value.RunNamespace, "actor_id")
			if err != nil {
				_ = bridge.Log(fmt.Sprintf("[audit] stage=%s actor=%s result=deny reason=%v", st.Name, actor, err))
				if !strings.Contains(err.Error(), commonpipeline.ErrGuardDenied.Error()) {
					return nil, fmt.Errorf("%w: stage %q: %v", commonpipeline.ErrGuardDenied, st.Name, err)
				}
				return nil, err
			}
			if retVal != starlark.True {
				reason := fmt.Sprintf("stage %q must explicitly return True (got %s)", st.Name, retVal.Type())
				_ = bridge.Log(fmt.Sprintf("[audit] stage=%s actor=%s result=deny reason=%s", st.Name, actor, reason))
				return nil, fmt.Errorf("%w: %s", commonpipeline.ErrGuardDenied, reason)
			}
			_ = bridge.Log(fmt.Sprintf("[audit] stage=%s actor=%s result=allow", st.Name, actor))
			continue
		}

		if err != nil {
			return nil, err
		}
		if retVal == nil || retVal == starlark.None {
			lastOut = map[string]any{}
			continue
		}
		// 返回值绝不允许携带原始密钥标记：任何误返回的 SecretRef 都会被脱敏。
		goRet := starlarkToGo(retVal, false)
		if m, ok := goRet.(map[string]any); ok {
			lastOut = m
		} else {
			lastOut = map[string]any{"result": goRet}
		}
	}
	if lastOut == nil {
		return map[string]any{}, nil
	}
	return lastOut, nil
}

// stageBridge 为单个阶段包装 HostBridge，在 guard 阶段收紧为只读同步模式并通过 vars.sys 暴露当前阶段名。
type stageBridge struct {
	parent    commonscript.HostBridge
	stageName string
	isGuard   bool
}

// RunID 返回当前运行实例 ID。
func (s *stageBridge) RunID() string { return s.parent.RunID() }

// PipelineName 返回当前流水线名称。
func (s *stageBridge) PipelineName() string { return s.parent.PipelineName() }

// StageName 返回当前正在执行的阶段名称。
func (s *stageBridge) StageName() string { return s.stageName }

// PipelineKind 返回当前阶段生效的流水线类型；guard 阶段强制为只读 query。
func (s *stageBridge) PipelineKind() commonpipeline.PipelineKind {
	if s.isGuard {
		return commonpipeline.KindQuery
	}
	return s.parent.PipelineKind()
}

// ExecutionMode 返回当前阶段生效的执行模式；guard 阶段强制为同步 sync。
func (s *stageBridge) ExecutionMode() commonpipeline.ExecutionMode {
	if s.isGuard {
		return commonpipeline.ModeSync
	}
	return s.parent.ExecutionMode()
}

// Log 输出当前阶段的日志消息。
func (s *stageBridge) Log(msg string) error { return s.parent.Log(msg) }

// GetVar 读取命名空间变量，并对 sys.stage 返回当前阶段名称。
func (s *stageBridge) GetVar(namespace, key string) (string, error) {
	if namespace == "sys" && key == "stage" {
		return s.stageName, nil
	}
	return s.parent.GetVar(namespace, key)
}

// SetRunnerVar 在非 guard 且为 command 类型时写入 runner 作用域变量。
func (s *stageBridge) SetRunnerVar(key, value string) error {
	if s.isGuard || s.PipelineKind() != commonpipeline.KindCommand {
		return fmt.Errorf("ctx.set_var is not allowed in guard or query stage")
	}
	return s.parent.SetRunnerVar(key, value)
}

// CallBinding 调用插件步骤；guard 阶段强制以只读同步能力校验调用。
func (s *stageBridge) CallBinding(stepType string, args map[string]any, kind commonpipeline.PipelineKind, mode commonpipeline.ExecutionMode) (map[string]any, error) {
	if s.isGuard {
		kind = commonpipeline.KindQuery
		mode = commonpipeline.ModeSync
	}
	if aware, ok := s.parent.(commonscript.StageAware); ok {
		aware.UseStage(s.stageName)
	}
	return s.parent.CallBinding(stepType, args, kind, mode)
}

// Query 委托底层桥接执行只读子查询流水线。
func (s *stageBridge) Query(pipelineName string, inputs map[string]any, secrets map[string]string) (map[string]any, error) {
	return s.parent.Query(pipelineName, inputs, secrets)
}

// Command 在非 guard 且为 command 类型时委托底层桥接调用子命令流水线。
func (s *stageBridge) Command(pipelineName string, inputs map[string]any, secrets map[string]string) (map[string]any, error) {
	if s.isGuard || s.PipelineKind() != commonpipeline.KindCommand {
		return nil, fmt.Errorf("ctx.command is not allowed in guard or query stage")
	}
	return s.parent.Command(pipelineName, inputs, secrets)
}

// FilterRunnerSecrets 按白名单筛选当前运行作用域内的密钥。
func (s *stageBridge) FilterRunnerSecrets(keys []string) map[string]string {
	return s.parent.FilterRunnerSecrets(keys)
}

// Sleep 在非 guard 且为 async 模式时挂起等待指定时长。
func (s *stageBridge) Sleep(d time.Duration) error {
	if s.isGuard || s.ExecutionMode() != commonpipeline.ModeAsync {
		return fmt.Errorf("ctx.sleep is not allowed in guard or sync stage")
	}
	return s.parent.Sleep(d)
}

// WaitEvent 在非 guard 且为 async 模式时等待匹配的外部事件或超时。
func (s *stageBridge) WaitEvent(event, matchKey string, timeout time.Duration) (map[string]any, bool, error) {
	if s.isGuard || s.ExecutionMode() != commonpipeline.ModeAsync {
		return nil, false, fmt.Errorf("ctx.wait_event is not allowed in guard or sync stage")
	}
	return s.parent.WaitEvent(event, matchKey, timeout)
}

// ListBindingTypes 返回当前阶段允许调用的步骤类型列表；guard 阶段按 query/sync 过滤。
func (s *stageBridge) ListBindingTypes(kind commonpipeline.PipelineKind, mode commonpipeline.ExecutionMode) []string {
	if s.isGuard {
		kind = commonpipeline.KindQuery
		mode = commonpipeline.ModeSync
	}
	return s.parent.ListBindingTypes(kind, mode)
}
