package script

import (
	"fmt"
	"sort"
	"strings"

	"go.starlark.net/starlark"

	commonscript "github.com/SongZihuan/hbots/botgate/common/script"
)

// --- Starlark env 对象（已挂载插件命名空间） ---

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

// --- 动态插件命名空间（如 env.http.get、env.kv.set） ---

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
