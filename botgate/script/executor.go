package script

import (
	"fmt"

	starlarkjson "go.starlark.net/lib/json"
	"go.starlark.net/starlark"
	"go.starlark.net/syntax"

	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	commonruntime "github.com/SongZihuan/hbots/botgate/common/runtime"
	commonscript "github.com/SongZihuan/hbots/botgate/common/script"
)

// RunStarlarkStage 加载已解析 Starlark 流水线并调用单个阶段函数。
// guard 阶段返回 Allowed 与 ReturnType，run 阶段返回脱敏后的 Output；
// 阶段循环、门禁收紧与审计日志均由编排层负责。
func RunStarlarkStage(p *commonpipeline.Pipeline, stage commonpipeline.PipelineStage, inputs map[string]any, rt commonruntime.Runtime) (*commonscript.StageResult, error) {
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

	fn, ok := globals[stage.Name].(starlark.Callable)
	if !ok {
		return nil, fmt.Errorf("%s: missing stage function %q", fileName, stage.Name)
	}

	inputsVal, err := goToStarlark(inputs)
	if err != nil {
		return nil, fmt.Errorf("convert inputs: %w", err)
	}

	ctxObj := &starCtx{rt: rt}
	envObj := &starEnv{rt: rt}

	callArgs := starlark.Tuple{ctxObj, inputsVal, envObj}
	if sfn, ok := fn.(*starlark.Function); ok && !sfn.HasVarargs() && sfn.NumParams() == 2 {
		callArgs = starlark.Tuple{ctxObj, inputsVal}
	}

	retVal, err := starlark.Call(thread, fn, callArgs, nil)
	if err != nil {
		return nil, err
	}

	if stage.Kind == commonpipeline.StageGuard {
		retType := "NoneType"
		if retVal != nil {
			retType = retVal.Type()
		}
		return &commonscript.StageResult{
			Allowed:    retVal == starlark.True,
			ReturnType: retType,
		}, nil
	}

	if retVal == nil || retVal == starlark.None {
		return &commonscript.StageResult{Output: map[string]any{}}, nil
	}
	// 返回值绝不允许携带原始密钥标记：任何误返回的 SecretRef 都会被脱敏。
	goRet := starlarkToGo(retVal, false)
	if m, ok := goRet.(map[string]any); ok {
		return &commonscript.StageResult{Output: m}, nil
	}
	return &commonscript.StageResult{Output: map[string]any{"result": goRet}}, nil
}
