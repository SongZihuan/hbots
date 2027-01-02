package script

import (
	"fmt"
	"strings"

	starlarkjson "go.starlark.net/lib/json"
	"go.starlark.net/starlark"
	"go.starlark.net/syntax"

	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	commonruntime "github.com/SongZihuan/hbots/botgate/common/runtime"
	"github.com/SongZihuan/hbots/botgate/common/value"
)

// RunStarlark 按源码顺序使用 rt 执行已解析 Starlark 流水线的全部阶段。
func RunStarlark(p *commonpipeline.Pipeline, inputs map[string]any, rt commonruntime.Runtime) (map[string]any, error) {
	stages := resolveStages(p)
	return RunStarlarkStages(p, inputs, rt, 0, len(stages))
}

// RunStarlarkStages 按顺序执行流水线的 [startIdx, endIdx) 阶段区间。
func RunStarlarkStages(p *commonpipeline.Pipeline, inputs map[string]any, rt commonruntime.Runtime, startIdx, endIdx int) (map[string]any, error) {
	return runStarlarkStagesWithFactory(p, inputs, rt, nil, startIdx, endIdx)
}

// runStarlarkStagesWithFactory 按顺序执行流水线的 [startIdx, endIdx) 阶段区间。
// 当提供 factory 时通过其 ForStage 包装阶段运行时；guard 阶段要求显式 return True（默认拒绝），并输出审计日志。
func runStarlarkStagesWithFactory(p *commonpipeline.Pipeline, inputs map[string]any, rt commonruntime.Runtime, factory commonruntime.Factory, startIdx, endIdx int) (map[string]any, error) {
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
			_ = rt.Log(msg)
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

		stageRT := rt
		if factory != nil {
			stageRT = factory.ForStage(rt, st.Name, st.Kind == commonpipeline.StageGuard)
		}
		ctxObj := &starCtx{rt: stageRT}
		envObj := &starEnv{rt: stageRT}

		callArgs := starlark.Tuple{ctxObj, inputsVal, envObj}
		if sfn, ok := fn.(*starlark.Function); ok && !sfn.HasVarargs() && sfn.NumParams() == 2 {
			callArgs = starlark.Tuple{ctxObj, inputsVal}
		}

		retVal, err := starlark.Call(thread, fn, callArgs, nil)
		if st.Kind == commonpipeline.StageGuard {
			actor, _ := rt.GetVar(value.RunNamespace, "actor_id")
			if err != nil {
				_ = rt.Log(fmt.Sprintf("[audit] stage=%s actor=%s result=deny reason=%v", st.Name, actor, err))
				if !strings.Contains(err.Error(), commonpipeline.ErrGuardDenied.Error()) {
					return nil, fmt.Errorf("%w: stage %q: %v", commonpipeline.ErrGuardDenied, st.Name, err)
				}
				return nil, err
			}
			if retVal != starlark.True {
				reason := fmt.Sprintf("stage %q must explicitly return True (got %s)", st.Name, retVal.Type())
				_ = rt.Log(fmt.Sprintf("[audit] stage=%s actor=%s result=deny reason=%s", st.Name, actor, reason))
				return nil, fmt.Errorf("%w: %s", commonpipeline.ErrGuardDenied, reason)
			}
			_ = rt.Log(fmt.Sprintf("[audit] stage=%s actor=%s result=allow", st.Name, actor))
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
