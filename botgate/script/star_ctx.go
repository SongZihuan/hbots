package script

import (
	"fmt"
	"sort"
	"time"

	"go.starlark.net/starlark"

	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	commonscript "github.com/SongZihuan/hbots/botgate/common/script"
	"github.com/SongZihuan/hbots/contract"
)

// --- 不透明密钥 Starlark 值 ---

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

// --- Starlark ctx 对象 ---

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
		// 绝不将原始密钥标记序列化进 vars.runner。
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
		// 绝不允许原始 SecretRef 标记泄漏进普通输入参数。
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
