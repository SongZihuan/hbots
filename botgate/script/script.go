package script

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"time"

	starlarkjson "go.starlark.net/lib/json"
	"go.starlark.net/starlark"
	"go.starlark.net/syntax"

	"github.com/SongZihuan/hbots/botgate/common/callctx"
	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	commonscript "github.com/SongZihuan/hbots/botgate/common/script"
	"github.com/SongZihuan/hbots/botgate/common/value"
	"github.com/SongZihuan/hbots/contract"
)

// ParseStarlark evaluates the top-level declarations of a *.star file to extract
// static pipeline metadata (via `pipeline(...)`) and ordered stages from top-level functions.
// Top-level def functions MUST strictly follow:
//
//	guard* -> run* -> [guard* -> run* ...] -> [helper_* ...]
//	- query pipelines must have exactly one guard* -> run* pair (both read-only sync).
//	- command pipelines may have one or more guard* -> run* pairs.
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
			// Silence top-level print during metadata loading.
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

// RunStarlark executes all stages of a parsed Starlark pipeline in source order using bridge.
func RunStarlark(p *commonpipeline.Pipeline, inputs map[string]any, bridge commonscript.HostBridge) (map[string]any, error) {
	stages := resolveStages(p)
	return RunStarlarkStages(p, inputs, bridge, 0, len(stages))
}

// RunStarlarkStages executes stages [startIdx, endIdx) of p in order.
// Guard stages automatically tighten the bridge to read-only sync mode, require
// an explicit `return True` (Fail-Closed), and emit structured audit logs.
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
		// Return values NEVER allow raw secret markers: any accidental SecretRef is redacted.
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

// LeadingGuardCount returns the number of consecutive guard stages at the beginning of p.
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

// stageBridge wraps HostBridge for a single stage, tightening guard stages to
// read-only sync mode and exposing the current stage name via vars.sys.
type stageBridge struct {
	parent    commonscript.HostBridge
	stageName string
	isGuard   bool
}

func (s *stageBridge) RunID() string        { return s.parent.RunID() }
func (s *stageBridge) PipelineName() string { return s.parent.PipelineName() }
func (s *stageBridge) StageName() string    { return s.stageName }
func (s *stageBridge) PipelineKind() commonpipeline.PipelineKind {
	if s.isGuard {
		return commonpipeline.KindQuery
	}
	return s.parent.PipelineKind()
}
func (s *stageBridge) ExecutionMode() commonpipeline.ExecutionMode {
	if s.isGuard {
		return commonpipeline.ModeSync
	}
	return s.parent.ExecutionMode()
}
func (s *stageBridge) Log(msg string) error { return s.parent.Log(msg) }
func (s *stageBridge) GetVar(namespace, key string) (string, error) {
	if namespace == "sys" && key == "stage" {
		return s.stageName, nil
	}
	return s.parent.GetVar(namespace, key)
}
func (s *stageBridge) SetRunnerVar(key, value string) error {
	if s.isGuard || s.PipelineKind() != commonpipeline.KindCommand {
		return fmt.Errorf("ctx.set_var is not allowed in guard or query stage")
	}
	return s.parent.SetRunnerVar(key, value)
}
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
func (s *stageBridge) Query(pipelineName string, inputs map[string]any, secrets map[string]string) (map[string]any, error) {
	return s.parent.Query(pipelineName, inputs, secrets)
}
func (s *stageBridge) Command(pipelineName string, inputs map[string]any, secrets map[string]string) (map[string]any, error) {
	if s.isGuard || s.PipelineKind() != commonpipeline.KindCommand {
		return nil, fmt.Errorf("ctx.command is not allowed in guard or query stage")
	}
	return s.parent.Command(pipelineName, inputs, secrets)
}
func (s *stageBridge) FilterRunnerSecrets(keys []string) map[string]string {
	return s.parent.FilterRunnerSecrets(keys)
}
func (s *stageBridge) Sleep(d time.Duration) error {
	if s.isGuard || s.ExecutionMode() != commonpipeline.ModeAsync {
		return fmt.Errorf("ctx.sleep is not allowed in guard or sync stage")
	}
	return s.parent.Sleep(d)
}
func (s *stageBridge) WaitEvent(event, matchKey string, timeout time.Duration) (map[string]any, bool, error) {
	if s.isGuard || s.ExecutionMode() != commonpipeline.ModeAsync {
		return nil, false, fmt.Errorf("ctx.wait_event is not allowed in guard or sync stage")
	}
	return s.parent.WaitEvent(event, matchKey, timeout)
}
func (s *stageBridge) ListBindingTypes(kind commonpipeline.PipelineKind, mode commonpipeline.ExecutionMode) []string {
	if s.isGuard {
		kind = commonpipeline.KindQuery
		mode = commonpipeline.ModeSync
	}
	return s.parent.ListBindingTypes(kind, mode)
}

// --- Opaque Secret Starlark Values ---

type starSecretRef struct {
	ref contract.SecretRef
}

func (s *starSecretRef) String() string        { return s.ref.Redacted() }
func (s *starSecretRef) Type() string          { return "secret_ref" }
func (s *starSecretRef) Freeze()               {}
func (s *starSecretRef) Truth() starlark.Bool  { return starlark.True }
func (s *starSecretRef) Hash() (uint32, error) { return 0, fmt.Errorf("unhashable type: secret_ref") }

type starSecretTemplate struct {
	tpl contract.SecretTemplate
}

func (s *starSecretTemplate) String() string       { return s.tpl.Redacted() }
func (s *starSecretTemplate) Type() string         { return "secret_template" }
func (s *starSecretTemplate) Freeze()              {}
func (s *starSecretTemplate) Truth() starlark.Bool { return starlark.True }
func (s *starSecretTemplate) Hash() (uint32, error) {
	return 0, fmt.Errorf("unhashable type: secret_template")
}

// --- Starlark ctx Object ---

type starCtx struct {
	bridge commonscript.HostBridge
}

var _ starlark.HasAttrs = (*starCtx)(nil)

func (c *starCtx) String() string        { return "<botgate.ctx>" }
func (c *starCtx) Type() string          { return "botgate.ctx" }
func (c *starCtx) Freeze()               {}
func (c *starCtx) Truth() starlark.Bool  { return starlark.True }
func (c *starCtx) Hash() (uint32, error) { return 0, fmt.Errorf("unhashable type: botgate.ctx") }

func (c *starCtx) AttrNames() []string {
	names := []string{
		"assert",
		"log",
		"pipeline",
		"query",
		"run_id",
		"secret",
		"secret_format",
		"stage",
		"var",
	}
	if c.bridge.PipelineKind() == commonpipeline.KindCommand {
		names = append(names, "command", "set_var")
	}
	if c.bridge.ExecutionMode() == commonpipeline.ModeAsync {
		names = append(names, "sleep", "wait_event")
	}
	sort.Strings(names)
	return names
}

func (c *starCtx) Attr(name string) (starlark.Value, error) {
	switch name {
	case "run_id":
		return starlark.String(c.bridge.RunID()), nil
	case "pipeline":
		return starlark.String(c.bridge.PipelineName()), nil
	case "stage":
		return starlark.String(c.bridge.StageName()), nil
	case "assert":
		return starlark.NewBuiltin("ctx.assert", c.fnAssert), nil
	case "log":
		return starlark.NewBuiltin("ctx.log", c.fnLog), nil
	case "var":
		return starlark.NewBuiltin("ctx.var", c.fnVar), nil
	case "set_var":
		if c.bridge.PipelineKind() != commonpipeline.KindCommand {
			return nil, nil
		}
		return starlark.NewBuiltin("ctx.set_var", c.fnSetVar), nil
	case "secret":
		return starlark.NewBuiltin("ctx.secret", c.fnSecret), nil
	case "secret_format":
		return starlark.NewBuiltin("ctx.secret_format", c.fnSecretFormat), nil
	case "query":
		return starlark.NewBuiltin("ctx.query", c.fnQuery), nil
	case "command":
		if c.bridge.PipelineKind() != commonpipeline.KindCommand {
			return nil, nil
		}
		return starlark.NewBuiltin("ctx.command", c.fnCommand), nil
	case "sleep":
		if c.bridge.ExecutionMode() != commonpipeline.ModeAsync {
			return nil, nil
		}
		return starlark.NewBuiltin("ctx.sleep", c.fnSleep), nil
	case "wait_event":
		if c.bridge.ExecutionMode() != commonpipeline.ModeAsync {
			return nil, nil
		}
		return starlark.NewBuiltin("ctx.wait_event", c.fnWaitEvent), nil
	}
	return nil, nil
}

func (c *starCtx) fnAssert(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var (
		cond starlark.Value
		msg  string
	)
	if err := starlark.UnpackArgs("ctx.assert", args, kwargs,
		"cond", &cond,
		"msg?", &msg,
	); err != nil {
		return nil, err
	}
	if cond == nil || !cond.Truth() {
		if msg == "" {
			msg = "assertion failed"
		}
		return nil, fmt.Errorf("%w: %s", commonpipeline.ErrGuardDenied, msg)
	}
	return starlark.True, nil
}

func (c *starCtx) fnSetVar(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var (
		key string
		val starlark.Value
	)
	if err := starlark.UnpackArgs("ctx.set_var", args, kwargs,
		"key", &key,
		"value", &val,
	); err != nil {
		return nil, err
	}
	if key == "" {
		return nil, fmt.Errorf("ctx.set_var: key is required")
	}
	var strVal string
	if s, ok := starlark.AsString(val); ok {
		strVal = s
	} else {
		// Never serialize raw secret markers into vars.runner.
		strVal = fmt.Sprint(starlarkToGo(val, false))
	}
	if err := c.bridge.SetRunnerVar(key, strVal); err != nil {
		return nil, err
	}
	return starlark.None, nil
}

func (c *starCtx) fnLog(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var msg starlark.Value
	if err := starlark.UnpackArgs("ctx.log", args, kwargs, "msg", &msg); err != nil {
		return nil, err
	}
	var text string
	if s, ok := starlark.AsString(msg); ok {
		text = s
	} else {
		text = msg.String()
	}
	if err := c.bridge.Log(text); err != nil {
		return nil, err
	}
	return starlark.None, nil
}

func (c *starCtx) fnVar(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, _ []starlark.Tuple) (starlark.Value, error) {
	var ns, key string
	switch len(args) {
	case 1:
		k, ok := starlark.AsString(args[0])
		if !ok {
			return nil, fmt.Errorf("ctx.var: key must be a string")
		}
		key = k
	case 2:
		n, ok1 := starlark.AsString(args[0])
		k, ok2 := starlark.AsString(args[1])
		if !ok1 || !ok2 {
			return nil, fmt.Errorf("ctx.var: namespace and key must be strings")
		}
		ns, key = n, k
	default:
		return nil, fmt.Errorf("ctx.var: expected (key) or (namespace, key)")
	}
	val, err := c.bridge.GetVar(ns, key)
	if err != nil {
		return nil, err
	}
	return starlark.String(val), nil
}

func (c *starCtx) fnSecret(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, _ []starlark.Tuple) (starlark.Value, error) {
	var ns, key string
	switch len(args) {
	case 1:
		k, ok := starlark.AsString(args[0])
		if !ok {
			return nil, fmt.Errorf("ctx.secret: key must be a string")
		}
		key = k
	case 2:
		n, ok1 := starlark.AsString(args[0])
		k, ok2 := starlark.AsString(args[1])
		if !ok1 || !ok2 {
			return nil, fmt.Errorf("ctx.secret: namespace and key must be strings")
		}
		ns, key = n, k
	default:
		return nil, fmt.Errorf("ctx.secret: expected (key) or (namespace, key)")
	}
	return &starSecretRef{ref: contract.SecretRef{Namespace: ns, Key: key}}, nil
}

func (c *starCtx) fnSecretFormat(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, _ []starlark.Tuple) (starlark.Value, error) {
	if len(args) < 2 {
		return nil, fmt.Errorf("ctx.secret_format: expected (template, secret_ref, ...)")
	}
	tpl, ok := starlark.AsString(args[0])
	if !ok {
		return nil, fmt.Errorf("ctx.secret_format: first argument must be a template string")
	}
	refs := make([]contract.SecretRef, 0, len(args)-1)
	for i := 1; i < len(args); i++ {
		sr, ok := args[i].(*starSecretRef)
		if !ok {
			return nil, fmt.Errorf("ctx.secret_format: argument %d must be a secret_ref from ctx.secret(...)", i)
		}
		refs = append(refs, sr.ref)
	}
	return &starSecretTemplate{tpl: contract.SecretTemplate{Template: tpl, Refs: refs}}, nil
}

func (c *starCtx) fnQuery(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	pipelineName, inputs, secretKeys, filterSecrets, err := unpackSubPipelineArgs("ctx.query", args, kwargs)
	if err != nil {
		return nil, err
	}
	secrets := map[string]string{}
	if filterSecrets {
		secrets = c.bridge.FilterRunnerSecrets(secretKeys)
	}
	out, err := c.bridge.Query(pipelineName, inputs, secrets)
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = map[string]any{}
	}
	return goToStarlark(out)
}

func (c *starCtx) fnCommand(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	pipelineName, inputs, secretKeys, filterSecrets, err := unpackSubPipelineArgs("ctx.command", args, kwargs)
	if err != nil {
		return nil, err
	}
	secrets := map[string]string{}
	if filterSecrets {
		secrets = c.bridge.FilterRunnerSecrets(secretKeys)
	}
	out, err := c.bridge.Command(pipelineName, inputs, secrets)
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = map[string]any{}
	}
	return goToStarlark(out)
}

func unpackSubPipelineArgs(fnName string, args starlark.Tuple, kwargs []starlark.Tuple) (string, map[string]any, []string, bool, error) {
	var (
		pipelineName string
		inputsVal    starlark.Value
		secretsVal   starlark.Value
	)
	if err := starlark.UnpackArgs(fnName, args, kwargs,
		"pipeline", &pipelineName,
		"inputs?", &inputsVal,
		"secrets?", &secretsVal,
	); err != nil {
		return "", nil, nil, false, err
	}
	if pipelineName == "" {
		return "", nil, nil, false, fmt.Errorf("%s: pipeline name is required", fnName)
	}
	inputs := map[string]any{}
	if inputsVal != nil && inputsVal != starlark.None {
		// Never allow raw SecretRef markers to leak into plain inputs.
		converted := starlarkToGo(inputsVal, false)
		m, ok := converted.(map[string]any)
		if !ok {
			return "", nil, nil, false, fmt.Errorf("%s: inputs must be a dict", fnName)
		}
		inputs = m
	}
	if secretsVal == nil || secretsVal == starlark.None {
		return pipelineName, inputs, nil, false, nil
	}
	switch sv := secretsVal.(type) {
	case *starlark.List:
		keys := make([]string, 0, sv.Len())
		for i := 0; i < sv.Len(); i++ {
			k, ok := starlark.AsString(sv.Index(i))
			if !ok {
				return "", nil, nil, false, fmt.Errorf("%s: secrets allowlist must contain strings", fnName)
			}
			keys = append(keys, k)
		}
		return pipelineName, inputs, keys, true, nil
	case starlark.Tuple:
		keys := make([]string, 0, len(sv))
		for _, item := range sv {
			k, ok := starlark.AsString(item)
			if !ok {
				return "", nil, nil, false, fmt.Errorf("%s: secrets allowlist must contain strings", fnName)
			}
			keys = append(keys, k)
		}
		return pipelineName, inputs, keys, true, nil
	case *starlark.Dict:
		if sv.Len() == 0 {
			return pipelineName, inputs, []string{}, true, nil
		}
		return "", nil, nil, false, fmt.Errorf("%s: secrets must be a list of allowed runner secret keys (e.g. [\"token\"] or [])", fnName)
	default:
		return "", nil, nil, false, fmt.Errorf("%s: secrets must be a list of allowed runner secret keys", fnName)
	}
}

func (c *starCtx) fnSleep(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var durStr string
	if err := starlark.UnpackArgs("ctx.sleep", args, kwargs, "duration", &durStr); err != nil {
		return nil, err
	}
	d, err := time.ParseDuration(durStr)
	if err != nil {
		return nil, fmt.Errorf("ctx.sleep: invalid duration %q: %w", durStr, err)
	}
	if err := c.bridge.Sleep(d); err != nil {
		return nil, err
	}
	return starlark.None, nil
}

func (c *starCtx) fnWaitEvent(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var (
		eventName  string
		matchKey   string
		timeoutStr string
	)
	if err := starlark.UnpackArgs("ctx.wait_event", args, kwargs,
		"event", &eventName,
		"match_key?", &matchKey,
		"timeout?", &timeoutStr,
	); err != nil {
		return nil, err
	}
	var timeout time.Duration
	if timeoutStr != "" {
		d, err := time.ParseDuration(timeoutStr)
		if err != nil {
			return nil, fmt.Errorf("ctx.wait_event: invalid timeout %q: %w", timeoutStr, err)
		}
		timeout = d
	}

	payload, timedOut, err := c.bridge.WaitEvent(eventName, matchKey, timeout)
	if err != nil {
		return nil, err
	}
	if timedOut {
		return starlark.None, nil
	}
	if payload == nil {
		payload = map[string]any{}
	}
	return goToStarlark(payload)
}

// --- Starlark env Object (Mounted Bindings Namespace) ---

type starEnv struct {
	bridge commonscript.HostBridge
}

var _ starlark.HasAttrs = (*starEnv)(nil)

func (e *starEnv) String() string        { return "<botgate.env>" }
func (e *starEnv) Type() string          { return "botgate.env" }
func (e *starEnv) Freeze()               {}
func (e *starEnv) Truth() starlark.Bool  { return starlark.True }
func (e *starEnv) Hash() (uint32, error) { return 0, fmt.Errorf("unhashable type: botgate.env") }

func (e *starEnv) AttrNames() []string {
	names := map[string]struct{}{
		"call": {},
	}
	for _, t := range e.bridge.ListBindingTypes(e.bridge.PipelineKind(), e.bridge.ExecutionMode()) {
		if ns, _, ok := strings.Cut(t, "."); ok {
			names[ns] = struct{}{}
		}
	}
	out := make([]string, 0, len(names))
	for k := range names {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (e *starEnv) Attr(name string) (starlark.Value, error) {
	if name == "call" {
		return starlark.NewBuiltin("env.call", e.fnCall), nil
	}
	prefix := name + "."
	for _, t := range e.bridge.ListBindingTypes(e.bridge.PipelineKind(), e.bridge.ExecutionMode()) {
		if strings.HasPrefix(t, prefix) {
			return &starNamespace{name: name, bridge: e.bridge}, nil
		}
	}
	return nil, nil
}

func (e *starEnv) fnCall(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("env.call: expected action name as first positional argument")
	}
	action, ok := starlark.AsString(args[0])
	if !ok {
		return nil, fmt.Errorf("env.call: action must be a string")
	}
	cfg := kwargsToMap(kwargs, true)
	out, err := e.bridge.CallBinding(action, cfg, e.bridge.PipelineKind(), e.bridge.ExecutionMode())
	if err != nil {
		return nil, err
	}
	return goToStarlark(out)
}

// --- Dynamic Binding Namespace (e.g. env.http.get, env.kv.set) ---

type starNamespace struct {
	name   string
	bridge commonscript.HostBridge
}

var _ starlark.HasAttrs = (*starNamespace)(nil)

func (n *starNamespace) String() string        { return fmt.Sprintf("<binding:%s>", n.name) }
func (n *starNamespace) Type() string          { return "binding." + n.name }
func (n *starNamespace) Freeze()               {}
func (n *starNamespace) Truth() starlark.Bool  { return starlark.True }
func (n *starNamespace) Hash() (uint32, error) { return 0, fmt.Errorf("unhashable type: %s", n.Type()) }

func (n *starNamespace) AttrNames() []string {
	prefix := n.name + "."
	var out []string
	for _, t := range n.bridge.ListBindingTypes(n.bridge.PipelineKind(), n.bridge.ExecutionMode()) {
		if strings.HasPrefix(t, prefix) {
			out = append(out, strings.TrimPrefix(t, prefix))
		}
	}
	sort.Strings(out)
	return out
}

func (n *starNamespace) Attr(op string) (starlark.Value, error) {
	fullType := n.name + "." + op
	for _, t := range n.bridge.ListBindingTypes(n.bridge.PipelineKind(), n.bridge.ExecutionMode()) {
		if t == fullType {
			return starlark.NewBuiltin(fullType, func(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				if len(args) > 0 {
					return nil, fmt.Errorf("%s: use keyword arguments (e.g. key=..., url=...)", fullType)
				}
				cfg := kwargsToMap(kwargs, true)
				out, err := n.bridge.CallBinding(fullType, cfg, n.bridge.PipelineKind(), n.bridge.ExecutionMode())
				if err != nil {
					return nil, err
				}
				return goToStarlark(out)
			}), nil
		}
	}
	return nil, nil
}

// --- Starlark <-> Go Value Conversion ---

func kwargsToMap(kwargs []starlark.Tuple, allowSecretMarkers bool) map[string]any {
	out := make(map[string]any, len(kwargs))
	for _, kv := range kwargs {
		k, _ := starlark.AsString(kv[0])
		out[k] = starlarkToGo(kv[1], allowSecretMarkers)
	}
	return out
}

func starlarkToGo(v starlark.Value, allowSecretMarkers bool) any {
	switch val := v.(type) {
	case nil, starlark.NoneType:
		return nil
	case starlark.Bool:
		return bool(val)
	case starlark.Int:
		if i, ok := val.Int64(); ok {
			return i
		}
		if u, ok := val.Uint64(); ok {
			return u
		}
		return json.Number(val.String())
	case starlark.Float:
		return float64(val)
	case starlark.String:
		return string(val)
	case *starSecretRef:
		if allowSecretMarkers {
			return val.ref.ToMarker()
		}
		return val.ref.Redacted()
	case *starSecretTemplate:
		if allowSecretMarkers {
			return val.tpl.ToMarker()
		}
		return val.tpl.Redacted()
	case *starlark.List:
		out := make([]any, val.Len())
		for i := 0; i < val.Len(); i++ {
			out[i] = starlarkToGo(val.Index(i), allowSecretMarkers)
		}
		return out
	case starlark.Tuple:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = starlarkToGo(item, allowSecretMarkers)
		}
		return out
	case *starlark.Dict:
		out := make(map[string]any, val.Len())
		for _, item := range val.Items() {
			k, ok := starlark.AsString(item[0])
			if !ok {
				k = item[0].String()
			}
			out[k] = starlarkToGo(item[1], allowSecretMarkers)
		}
		return out
	default:
		return val.String()
	}
}

func goToStarlark(v any) (starlark.Value, error) {
	switch val := v.(type) {
	case nil:
		return starlark.None, nil
	case bool:
		return starlark.Bool(val), nil
	case int:
		return starlark.MakeInt(val), nil
	case int8:
		return starlark.MakeInt(int(val)), nil
	case int16:
		return starlark.MakeInt(int(val)), nil
	case int32:
		return starlark.MakeInt(int(val)), nil
	case int64:
		return starlark.MakeInt64(val), nil
	case uint:
		return starlark.MakeUint(val), nil
	case uint8:
		return starlark.MakeUint(uint(val)), nil
	case uint16:
		return starlark.MakeUint(uint(val)), nil
	case uint32:
		return starlark.MakeUint(uint(val)), nil
	case uint64:
		return starlark.MakeUint64(val), nil
	case uintptr:
		return starlark.MakeUint64(uint64(val)), nil
	case *big.Int:
		if val == nil {
			return starlark.None, nil
		}
		return starlark.MakeBigInt(val), nil
	case big.Int:
		return starlark.MakeBigInt(&val), nil
	case json.Number:
		return jsonNumberToStarlark(val), nil
	case float32:
		return starlark.Float(float64(val)), nil
	case float64:
		return starlark.Float(val), nil
	case string:
		return starlark.String(val), nil
	case map[string]any:
		d := starlark.NewDict(len(val))
		keys := make([]string, 0, len(val))
		for k := range val {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			sv, err := goToStarlark(val[k])
			if err != nil {
				return nil, err
			}
			if err := d.SetKey(starlark.String(k), sv); err != nil {
				return nil, err
			}
		}
		return d, nil
	case map[string]string:
		d := starlark.NewDict(len(val))
		keys := make([]string, 0, len(val))
		for k := range val {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if err := d.SetKey(starlark.String(k), starlark.String(val[k])); err != nil {
				return nil, err
			}
		}
		return d, nil
	case []any:
		items := make([]starlark.Value, len(val))
		for i, item := range val {
			sv, err := goToStarlark(item)
			if err != nil {
				return nil, err
			}
			items[i] = sv
		}
		return starlark.NewList(items), nil
	case []string:
		items := make([]starlark.Value, len(val))
		for i, s := range val {
			items[i] = starlark.String(s)
		}
		return starlark.NewList(items), nil
	default:
		if raw, err := json.Marshal(val); err == nil {
			var normalized any
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.UseNumber()
			if err := dec.Decode(&normalized); err == nil {
				switch normalized.(type) {
				case map[string]any, []any, bool, json.Number, float64, string, nil:
					return goToStarlark(normalized)
				}
			}
		}
		return starlark.String(fmt.Sprint(val)), nil
	}
}

const (
	maxJSONNumberLen = 1024
	maxExactIntExp   = 1000
)

func jsonNumberToStarlark(n json.Number) starlark.Value {
	if i, err := n.Int64(); err == nil {
		return starlark.MakeInt64(i)
	}
	s := n.String()
	if u, err := strconv.ParseUint(s, 10, 64); err == nil {
		return starlark.MakeUint64(u)
	}
	if bi, ok := parseExactJSONBigInt(s); ok {
		return starlark.MakeBigInt(bi)
	}
	if f, err := n.Float64(); err == nil {
		return starlark.Float(f)
	}
	return starlark.String(s)
}

func parseExactJSONBigInt(s string) (*big.Int, bool) {
	if len(s) == 0 || len(s) > maxJSONNumberLen {
		return nil, false
	}
	body := s
	if body[0] == '-' {
		body = body[1:]
	}
	mantissa, expStr, hasExp := body, "", false
	if idx := strings.IndexAny(body, "eE"); idx >= 0 {
		mantissa = body[:idx]
		expStr = body[idx+1:]
		hasExp = true
	}
	intPart, fracPart, hasDot := strings.Cut(mantissa, ".")
	if intPart == "" || !allASCIIDigits(intPart) || (hasDot && (fracPart == "" || !allASCIIDigits(fracPart))) {
		return nil, false
	}
	if hasExp {
		expDigits := expStr
		if expDigits != "" && (expDigits[0] == '+' || expDigits[0] == '-') {
			expDigits = expDigits[1:]
		}
		if expDigits == "" || !allASCIIDigits(expDigits) {
			return nil, false
		}
	}
	if !hasDot && !hasExp {
		bi, ok := new(big.Int).SetString(s, 10)
		return bi, ok
	}
	if strings.TrimLeft(intPart+fracPart, "0") == "" {
		return new(big.Int), true
	}
	if hasExp {
		exp, err := strconv.ParseInt(expStr, 10, 64)
		if err != nil || exp > maxExactIntExp || exp < -maxExactIntExp {
			return nil, false
		}
	}
	rat, ok := new(big.Rat).SetString(s)
	if !ok || !rat.IsInt() {
		return nil, false
	}
	return new(big.Int).Set(rat.Num()), true
}

func allASCIIDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// --- Inline Sync ScriptRunner ---

// Engine 实现 common/script.Engine，负责 Starlark 脚本解析、整段/分段执行、同步内联执行与前置门禁预检。
type Engine struct {
	Registry *Registry
	Gate     commonpipeline.Gate
}

var _ commonscript.Engine = (*Engine)(nil)

// NewEngine 创建绑定指定步骤注册表的 Starlark 脚本引擎。
func NewEngine(registry *Registry) *Engine {
	return &Engine{Registry: registry}
}

// SetGate wires the Gate used by ctx.query and ctx.command inside sync pipelines.
func (r *Engine) SetGate(g commonpipeline.Gate) {
	r.Gate = g
}

// Parse parses and validates a Starlark pipeline definition.
func (r *Engine) Parse(fileName, source string) (*commonpipeline.Pipeline, error) {
	return ParseStarlark(fileName, source)
}

// Run executes all stages of a parsed Starlark pipeline using bridge.
func (r *Engine) Run(p *commonpipeline.Pipeline, inputs map[string]any, bridge commonscript.HostBridge) (map[string]any, error) {
	return RunStarlark(p, inputs, bridge)
}

// RunStages executes stages [startIdx, endIdx) of p using bridge.
func (r *Engine) RunStages(p *commonpipeline.Pipeline, inputs map[string]any, bridge commonscript.HostBridge, startIdx, endIdx int) (map[string]any, error) {
	return RunStarlarkStages(p, inputs, bridge, startIdx, endIdx)
}

func (r *Engine) RunSync(ctx context.Context, p *commonpipeline.Pipeline, state *contract.StepState, initialSecrets map[string]string) (map[string]any, error) {
	return RunStarlark(p, state.Inputs, r.newBridge(ctx, p, state, initialSecrets))
}

// RunPreFlightGuards executes the leading guard_* stage synchronously before
// launching an async pipeline, returning the next stage index along with any
// vars.runner / secrets.runner populated during pre-flight verification.
func (r *Engine) RunPreFlightGuards(ctx context.Context, p *commonpipeline.Pipeline, state *contract.StepState, initialSecrets map[string]string) (*commonscript.PreFlightResult, error) {
	guardCount := LeadingGuardCount(p)
	if guardCount == 0 {
		return &commonscript.PreFlightResult{
			NextStage:  0,
			RunSecrets: initialSecrets,
		}, nil
	}
	bridge := r.newBridge(ctx, p, state, initialSecrets)
	if _, err := RunStarlarkStages(p, state.Inputs, bridge, 0, guardCount); err != nil {
		return nil, err
	}
	return &commonscript.PreFlightResult{
		NextStage:  guardCount,
		RunVars:    bridge.runVars.Snapshot(),
		RunSecrets: bridge.runSecrets.Snapshot(),
	}, nil
}

func (r *Engine) newBridge(ctx context.Context, p *commonpipeline.Pipeline, state *contract.StepState, initialSecrets map[string]string) *syncBridge {
	runVars := value.NewRunScoped(state.Vars, nil)
	runSecrets := value.NewRunScoped(state.Secrets, initialSecrets)
	scopedState := *state
	scopedState.Vars = value.AttachSys(runVars, value.SysValues(runIDOf(state), p.Name, "", value.ActorIDFromState(ctx, state)))
	scopedState.Secrets = runSecrets
	scopedState.SetRunVar = runVars.Set
	scopedState.SetRunSecret = runSecrets.Set
	return &syncBridge{ctx: ctx, pipeline: p, state: &scopedState, runVars: runVars, runSecrets: runSecrets, registry: r.Registry, gate: r.Gate}
}

type syncBridge struct {
	ctx        context.Context
	pipeline   *commonpipeline.Pipeline
	state      *contract.StepState
	runVars    *value.RunScoped
	runSecrets *value.RunScoped
	registry   *Registry
	gate       commonpipeline.Gate
	stage      string
}

func (b *syncBridge) UseStage(name string) { b.stage = name }

func runIDOf(state *contract.StepState) string {
	if state != nil && state.Run != nil {
		return state.Run.ID
	}
	return ""
}

func (b *syncBridge) RunID() string {
	return runIDOf(b.state)
}
func (b *syncBridge) PipelineName() string            { return b.pipeline.Name }
func (b *syncBridge) StageName() string               { return b.stage }
func (b *syncBridge) PipelineKind() commonpipeline.PipelineKind { return b.pipeline.Kind }
func (b *syncBridge) ExecutionMode() commonpipeline.ExecutionMode {
	return commonpipeline.ModeSync
}

func (b *syncBridge) Log(msg string) error {
	runID := b.RunID()
	if runID == "" {
		runID = "-"
	}
	log.Printf("[pipeline:%s run:%s] %s", b.pipeline.Name, runID, msg)
	return nil
}

func (b *syncBridge) GetVar(namespace, key string) (string, error) {
	if namespace == value.SysNamespace {
		return value.LookupSys(value.SysValues(b.RunID(), b.PipelineName(), b.StageName(), value.ActorIDFromState(b.ctx, b.state)), key)
	}
	return b.runVars.Get(b.ctx, namespace, key)
}

func (b *syncBridge) SetRunnerVar(key, value string) error {
	b.runVars.Set(key, value)
	return nil
}

func (b *syncBridge) CallBinding(stepType string, args map[string]any, kind commonpipeline.PipelineKind, mode commonpipeline.ExecutionMode) (map[string]any, error) {
	exec, err := b.registry.GetAllowed(stepType, kind, mode)
	if err != nil {
		return nil, err
	}
	childCtx, err := callctx.Derive(b.ctx)
	if err != nil {
		return nil, err
	}
	step := contract.StepSpec{
		ID:     stepType,
		Type:   stepType,
		Config: args,
	}
	sys := value.SysValues(b.RunID(), b.PipelineName(), b.StageName(), value.ActorIDFromState(b.ctx, b.state))
	return exec.Execute(childCtx, step, value.ScopeStepState(b.state, exec, step, sys))
}

func (b *syncBridge) Query(pipelineName string, inputs map[string]any, secrets map[string]string) (map[string]any, error) {
	if b.gate == nil {
		return nil, fmt.Errorf("ctx.query: gate not configured")
	}
	childCtx, err := callctx.Derive(b.ctx)
	if err != nil {
		return nil, err
	}
	childCtx = contract.ContextWithCallChain(childCtx, contract.AppendCallFrame(contract.CallChainFromContext(b.ctx), b.PipelineName(), b.state.Inputs))
	res, err := b.gate.Query(childCtx, commonpipeline.ExecuteRequest{
		PipelineName: pipelineName,
		Inputs:       inputs,
		Secrets:      secrets,
	})
	if err != nil {
		return nil, err
	}
	if res == nil || res.Output == nil {
		return map[string]any{}, nil
	}
	return res.Output, nil
}

func (b *syncBridge) Command(pipelineName string, inputs map[string]any, secrets map[string]string) (map[string]any, error) {
	if b.PipelineKind() != commonpipeline.KindCommand {
		return nil, fmt.Errorf("ctx.command is only available in command pipelines")
	}
	if b.gate == nil {
		return nil, fmt.Errorf("ctx.command: gate not configured")
	}
	childCtx, err := callctx.Derive(b.ctx)
	if err != nil {
		return nil, err
	}
	childCtx = contract.ContextWithCallChain(childCtx, contract.AppendCallFrame(contract.CallChainFromContext(b.ctx), b.PipelineName(), b.state.Inputs))
	res, err := b.gate.Command(childCtx, commonpipeline.ExecuteRequest{
		PipelineName: pipelineName,
		Inputs:       inputs,
		Secrets:      secrets,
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

func (b *syncBridge) FilterRunnerSecrets(keys []string) map[string]string {
	out := make(map[string]string, len(keys))
	snap := b.runSecrets.Snapshot()
	for _, k := range keys {
		if v, ok := snap[k]; ok {
			out[k] = v
		}
	}
	return out
}

func (b *syncBridge) Sleep(_ time.Duration) error {
	return fmt.Errorf("ctx.sleep is only available in async pipelines")
}

func (b *syncBridge) WaitEvent(_, _ string, _ time.Duration) (map[string]any, bool, error) {
	return nil, false, fmt.Errorf("ctx.wait_event is only available in async pipelines")
}

func (b *syncBridge) ListBindingTypes(kind commonpipeline.PipelineKind, mode commonpipeline.ExecutionMode) []string {
	if b.registry == nil {
		return nil
	}
	return b.registry.AllowedTypes(kind, mode)
}
