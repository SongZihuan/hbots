package pipeline

const (
	// Unlimited 在用作 MaxDepth 或 MaxCalls 时表示不限制。
	Unlimited = -1
	// DefaultMaxDepth 是系统默认的子调用最大嵌套深度。
	DefaultMaxDepth = 8
	// DefaultMaxCalls 是系统默认的派生调用最大总次数（-1 表示不限制）。
	DefaultMaxCalls = Unlimited
)

// CallLimits 配置派生调用（子流水线与步骤）的系统级上限。
// 值为 0 时回退至包默认值；为 -1（Unlimited）时禁用对应限制。
type CallLimits struct {
	MaxDepth int `koanf:"max_depth" json:"max_depth" yaml:"max_depth"`
	MaxCalls int `koanf:"max_calls" json:"max_calls" yaml:"max_calls"`
}

// Normalize 将零值解析为默认值并返回规范化后的调用上限。
func (l CallLimits) Normalize() CallLimits {
	out := l
	if out.MaxDepth == 0 {
		out.MaxDepth = DefaultMaxDepth
	} else if out.MaxDepth < Unlimited {
		out.MaxDepth = Unlimited
	}
	if out.MaxCalls == 0 {
		out.MaxCalls = DefaultMaxCalls
	} else if out.MaxCalls < Unlimited {
		out.MaxCalls = Unlimited
	}
	return out
}
