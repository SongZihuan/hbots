package script

import (
	"fmt"
	"strings"

	starlarkjson "go.starlark.net/lib/json"
	"go.starlark.net/starlark"
	"go.starlark.net/syntax"

	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
)

// ParseStarlark 解析并校验 *.star 文件的顶层 pipeline(...) 声明与严格交替的阶段函数。
// 顶层 def 函数必须严格遵守以下顺序：
//
//	guard* -> run* -> [guard* -> run* ...] -> [helper_* ...]
//
//	- query 流水线必须恰好包含一对 guard* -> run*（均为只读同步）；
//	- command 流水线可包含一对或多对 guard* -> run*。
func ParseStarlark(fileName string, source string) (*commonpipeline.Pipeline, error) {
	stages, err := extractStagesFromAST(fileName, source)
	if err != nil {
		return nil, err
	}

	var parsed *commonpipeline.Pipeline

	pipelineFn := starlark.NewBuiltin("pipeline", func(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		var (
			name        string
			kind        string
			mode        string
			description string
			inputsDict  *starlark.Dict
			maxDepthVal starlark.Value
			maxCallsVal starlark.Value
		)
		if err := starlark.UnpackArgs("pipeline", args, kwargs,
			"name", &name,
			"kind", &kind,
			"mode?", &mode,
			"description?", &description,
			"inputs?", &inputsDict,
			"max_depth?", &maxDepthVal,
			"max_calls?", &maxCallsVal,
		); err != nil {
			return nil, err
		}
		if name == "" {
			return nil, fmt.Errorf("pipeline name is required")
		}

		pKind := commonpipeline.PipelineKind(kind)
		pMode := commonpipeline.ExecutionMode(mode)
		if pKind == commonpipeline.KindQuery && pMode == "" {
			pMode = commonpipeline.ModeSync
		}

		p := &commonpipeline.Pipeline{
			Name:        name,
			Kind:        pKind,
			Mode:        pMode,
			Description: description,
			FileName:    fileName,
			Script:      source,
		}
		if maxDepthVal != nil && maxDepthVal != starlark.None {
			v, err := starlark.AsInt32(maxDepthVal)
			if err != nil {
				return nil, fmt.Errorf("pipeline %q: max_depth must be an integer", name)
			}
			p.MaxDepth = &v
		}
		if maxCallsVal != nil && maxCallsVal != starlark.None {
			v, err := starlark.AsInt32(maxCallsVal)
			if err != nil {
				return nil, fmt.Errorf("pipeline %q: max_calls must be an integer", name)
			}
			p.MaxCalls = &v
		}
		if err := p.Validate(); err != nil {
			return nil, fmt.Errorf("pipeline %q: %w", name, err)
		}
		if inputsDict != nil {
			p.Inputs = make(map[string]string, inputsDict.Len())
			for _, item := range inputsDict.Items() {
				k, ok1 := starlark.AsString(item[0])
				v, ok2 := starlark.AsString(item[1])
				if !ok1 || !ok2 {
					return nil, fmt.Errorf("inputs schema must map string -> string")
				}
				p.Inputs[k] = v
			}
		}
		parsed = p
		return starlark.None, nil
	})

	thread := &starlark.Thread{
		Name: "parse:" + fileName,
		Print: func(_ *starlark.Thread, _ string) {
			// 解析元数据阶段静默忽略顶层 print 输出。
		},
	}
	predeclared := starlark.StringDict{
		"pipeline": pipelineFn,
		"json":     starlarkjson.Module,
	}

	globals, err := starlark.ExecFileOptions(&syntax.FileOptions{}, thread, fileName, source, predeclared)
	if err != nil {
		return nil, fmt.Errorf("parse starlark %s: %w", fileName, err)
	}
	if parsed == nil {
		return nil, fmt.Errorf("%s: missing top-level pipeline(...) declaration", fileName)
	}
	if len(stages) == 0 {
		return nil, fmt.Errorf("%s: pipeline must declare at least one guard* -> run* stage pair", fileName)
	}
	if parsed.Kind == commonpipeline.KindQuery && len(stages) != 2 {
		return nil, fmt.Errorf("%s: query pipeline must have exactly one guard* -> run* stage pair (got %d stages)", fileName, len(stages))
	}
	for _, st := range stages {
		fnVal, ok := globals[st.Name]
		if !ok {
			return nil, fmt.Errorf("%s: missing stage function %q", fileName, st.Name)
		}
		if _, ok := fnVal.(starlark.Callable); !ok {
			return nil, fmt.Errorf("%s: %q must be a function", fileName, st.Name)
		}
	}
	parsed.Stages = stages
	return parsed, nil
}

// extractStagesFromAST 从 Starlark 语法树中按顺序提取并校验顶层 guard*/run*/helper_* 函数声明。
func extractStagesFromAST(fileName, source string) ([]commonpipeline.PipelineStage, error) {
	file, err := (&syntax.FileOptions{}).Parse(fileName, source, 0)
	if err != nil {
		return nil, fmt.Errorf("parse starlark %s: %w", fileName, err)
	}
	var (
		stages     []commonpipeline.PipelineStage
		seenHelper bool
		lastPos    syntax.Position
	)
	for _, stmt := range file.Stmts {
		def, ok := stmt.(*syntax.DefStmt)
		if !ok {
			continue
		}
		name := def.Name.Name
		switch {
		case name == "guard" || strings.HasPrefix(name, "guard_"):
			if seenHelper {
				return nil, syntax.Error{Pos: def.Def, Msg: fmt.Sprintf("stage %q cannot appear after helper_* functions", name)}
			}
			if len(stages)%2 != 0 {
				return nil, syntax.Error{Pos: def.Def, Msg: fmt.Sprintf("expected run* stage after %q, got %q (stages must strictly alternate guard* -> run*)", stages[len(stages)-1].Name, name)}
			}
			stages = append(stages, commonpipeline.PipelineStage{Name: name, Kind: commonpipeline.StageGuard})
			lastPos = def.Def
		case name == "run" || strings.HasPrefix(name, "run_"):
			if seenHelper {
				return nil, syntax.Error{Pos: def.Def, Msg: fmt.Sprintf("stage %q cannot appear after helper_* functions", name)}
			}
			if len(stages)%2 != 1 {
				return nil, syntax.Error{Pos: def.Def, Msg: fmt.Sprintf("expected guard* stage before %q (stages must strictly alternate guard* -> run*)", name)}
			}
			stages = append(stages, commonpipeline.PipelineStage{Name: name, Kind: commonpipeline.StageRun})
			lastPos = def.Def
		case strings.HasPrefix(name, "helper_"):
			seenHelper = true
		default:
			return nil, syntax.Error{Pos: def.Def, Msg: fmt.Sprintf("top-level function %q must use prefix guard_, run_, or helper_ (or be named guard/run)", name)}
		}
	}
	if len(stages)%2 != 0 {
		return nil, syntax.Error{Pos: lastPos, Msg: fmt.Sprintf("guard stage %q must be followed by a run* stage", stages[len(stages)-1].Name)}
	}
	return stages, nil
}

// resolveStages 返回流水线的阶段列表；若尚未缓存则尝试从源码解析，失败时退回默认单 run 阶段。
func resolveStages(p *commonpipeline.Pipeline) []commonpipeline.PipelineStage {
	if len(p.Stages) > 0 {
		return p.Stages
	}
	if p.Script != "" {
		if parsed, err := extractStagesFromAST(p.FileName, p.Script); err == nil && len(parsed) > 0 {
			return parsed
		}
	}
	return []commonpipeline.PipelineStage{{Name: "run", Kind: commonpipeline.StageRun}}
}

// LeadingGuardCount 返回流水线开头连续 guard 阶段的数量。
func LeadingGuardCount(p *commonpipeline.Pipeline) int {
	stages := resolveStages(p)
	n := 0
	for _, st := range stages {
		if st.Kind != commonpipeline.StageGuard {
			break
		}
		n++
	}
	return n
}
