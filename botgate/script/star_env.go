package script

import (
	"fmt"
	"sort"
	"strings"

	"go.starlark.net/starlark"

	commonscript "github.com/SongZihuan/hbots/botgate/common/script"
)

// --- Starlark env 对象（已挂载插件命名空间） ---

// starEnv 向 Starlark 阶段函数暴露 env.call 及已挂载插件的命名空间入口。
type starEnv struct {
	bridge commonscript.HostBridge
}

var _ starlark.HasAttrs = (*starEnv)(nil)

// String 返回 env 对象的可读标识。
func (e *starEnv) String() string { return "<botgate.env>" }

// Type 返回 Starlark 类型名 "botgate.env"。
func (e *starEnv) Type() string { return "botgate.env" }

// Freeze 实现 starlark.Value 接口。
func (e *starEnv) Freeze() {}

// Truth 始终返回 starlark.True。
func (e *starEnv) Truth() starlark.Bool { return starlark.True }

// Hash 拒绝将 env 对象用作哈希键。
func (e *starEnv) Hash() (uint32, error) { return 0, fmt.Errorf("unhashable type: botgate.env") }

// AttrNames 返回 "call" 及当前模式下可用的插件命名空间列表。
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

// Attr 按名称返回 env.call 内置函数或对应插件命名空间代理对象。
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

// fnCall 实现 env.call(action, **kwargs)，直接按动作名调用步骤执行器。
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

// starNamespace 表示 env 下单个插件命名空间代理（如 env.http、env.kv）。
type starNamespace struct {
	name   string
	bridge commonscript.HostBridge
}

var _ starlark.HasAttrs = (*starNamespace)(nil)

// String 返回命名空间代理的可读标识。
func (n *starNamespace) String() string { return fmt.Sprintf("<binding:%s>", n.name) }

// Type 返回 Starlark 类型名 "binding.<name>"。
func (n *starNamespace) Type() string { return "binding." + n.name }

// Freeze 实现 starlark.Value 接口。
func (n *starNamespace) Freeze() {}

// Truth 始终返回 starlark.True。
func (n *starNamespace) Truth() starlark.Bool { return starlark.True }

// Hash 拒绝将命名空间代理用作哈希键。
func (n *starNamespace) Hash() (uint32, error) { return 0, fmt.Errorf("unhashable type: %s", n.Type()) }

// AttrNames 返回该命名空间下当前模式下可用的操作名列表。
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

// Attr 返回指定操作名对应的关键字参数调用函数。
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
