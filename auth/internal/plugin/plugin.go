package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/SongZihuan/hbots/contract"
)

// SignedContextPrefix 标记内部 HMAC 签名身份上下文的前缀。
const SignedContextPrefix = "hbsc1:"

// Identity 表示插件侧持有的已验明身份快照。
type Identity struct {
	ID     string
	Name   string
	Status string
	Roles  []string
}

// Provider 将不透明 Bearer 令牌校验为 [Identity]。
type Provider interface {
	VerifyToken(plain string) (*Identity, error)
}

// SignedContextVerifier 校验绑定流水线名与入参的内部 hbsc1: HMAC 签名票据。
type SignedContextVerifier interface {
	VerifySignedContext(token, pipelineName string, inputs map[string]any) (*Identity, error)
}

// SignedContextExpectVerifier 在流水线绑定校验之外，核对期望的签名身份与可选签发方。
// capacity 为空时由实现按 requester 处理；issuer 为空时不限制签发方。
type SignedContextExpectVerifier interface {
	VerifySignedContextExpect(token, pipelineName string, inputs map[string]any, issuer, capacity string) (*Identity, error)
}

// plugin 实现身份认证的 [contract.Plugin] 接口。
type plugin struct{ provider Provider }

// New 将 [Provider] 适配为提供令牌校验与身份查询能力的 [contract.Plugin]。
func New(p Provider) contract.Plugin { return &plugin{provider: p} }

// Name 返回插件名称。
func (p *plugin) Name() string { return "auth" }

// Register 向宿主注册 auth.verify、auth.me 与 auth.sign 步骤。
func (p *plugin) Register(r contract.Registrar) error {
	if p.provider == nil {
		return fmt.Errorf("auth provider is required")
	}
	r.RegisterStep(step{provider: p.provider, typ: "auth.verify"})
	r.RegisterStep(step{provider: p.provider, typ: "auth.me"})
	r.RegisterStep(signStep{provider: p.provider})
	return nil
}

// BoundTokenIssuer 定义按外部渠道绑定签发目标流水线受限令牌的能力。
type BoundTokenIssuer interface {
	IssueBoundPipelineToken(channel, externalID, pipeline string, inputs map[string]any) (string, error)
}

// signStep 实现 auth.sign 步骤。
type signStep struct{ provider Provider }

// Type 返回步骤类型名。
func (signStep) Type() string { return "auth.sign" }

// Capabilities 声明 auth.sign 为可写且支持双模式的步骤。
func (signStep) Capabilities() contract.StepCapabilities {
	return contract.StepCapabilities{ReadOnly: false, Modes: contract.StepBoth}
}

// Execute 按渠道绑定签发受限流水线令牌并写入运行作用域密钥。
func (s signStep) Execute(_ context.Context, spec contract.StepSpec, state *contract.StepState) (map[string]any, error) {
	issuer, ok := s.provider.(BoundTokenIssuer)
	if !ok {
		return nil, fmt.Errorf("unauthorized")
	}
	if spec.Config != nil {
		if _, present := spec.Config["user_id"]; present {
			return nil, fmt.Errorf("user_id is not accepted")
		}
		if _, present := spec.Config["user"]; present {
			return nil, fmt.Errorf("user is not accepted")
		}
	}
	channel, err := configString(spec, "channel")
	if err != nil {
		return nil, err
	}
	externalID, err := configString(spec, "external_id")
	if err != nil {
		return nil, err
	}
	pipeline, err := configString(spec, "pipeline")
	if err != nil {
		return nil, err
	}
	secretKey := "token"
	if spec.Config != nil {
		if raw, present := spec.Config["secret"]; present && raw != nil {
			secretKey, err = configString(spec, "secret")
			if err != nil {
				return nil, err
			}
		}
	}
	var inputs map[string]any
	if spec.Config != nil {
		if raw, present := spec.Config["inputs"]; present && raw != nil {
			var ok bool
			inputs, ok = raw.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("inputs must be an object")
			}
		}
	}
	token, err := issuer.IssueBoundPipelineToken(channel, externalID, pipeline, inputs)
	if err != nil {
		return nil, err
	}
	if state == nil || state.SetRunSecret == nil {
		return nil, fmt.Errorf("run secret writer is required")
	}
	state.SetRunSecret(secretKey, token)
	return map[string]any{"ok": true, "secret": secretKey}, nil
}

// configString 从步骤配置读取并校验非空字符串字段。
func configString(spec contract.StepSpec, key string) (string, error) {
	if spec.Config == nil {
		return "", fmt.Errorf("%s is required", key)
	}
	raw, present := spec.Config[key]
	if !present || raw == nil {
		return "", fmt.Errorf("%s is required", key)
	}
	switch v := raw.(type) {
	case string:
		if strings.TrimSpace(v) == "" {
			return "", fmt.Errorf("%s is required", key)
		}
		return strings.TrimSpace(v), nil
	case fmt.Stringer:
		s := strings.TrimSpace(v.String())
		if s == "" {
			return "", fmt.Errorf("%s is required", key)
		}
		return s, nil
	default:
		s := strings.TrimSpace(fmt.Sprint(v))
		if s == "" || s == "<nil>" {
			return "", fmt.Errorf("%s is required", key)
		}
		return s, nil
	}
}

// step 实现 auth.verify 与 auth.me 只读步骤。
type step struct {
	provider Provider
	typ      string
}

// Type 返回步骤类型名。
func (s step) Type() string { return s.typ }

// Capabilities 声明 auth.verify 与 auth.me 为只读且支持双模式的步骤。
func (step) Capabilities() contract.StepCapabilities {
	return contract.StepCapabilities{ReadOnly: true, Modes: contract.StepBoth}
}

// Execute 执行身份校验，并在 auth.verify 通过时写入 actor_* 运行变量。
func (s step) Execute(ctx context.Context, spec contract.StepSpec, state *contract.StepState) (map[string]any, error) {
	user, err := s.resolve(ctx, spec, state)
	if err != nil {
		return nil, err
	}
	if s.typ == "auth.me" {
		return map[string]any{"id": user.ID, "name": user.Name, "status": user.Status, "roles": user.Roles}, nil
	}
	if spec.Config != nil {
		if role, _ := spec.Config["role"].(string); strings.TrimSpace(role) != "" && !slices.Contains(user.Roles, strings.TrimSpace(role)) {
			return nil, fmt.Errorf("identity %q lacks role %q", user.ID, role)
		}
	}
	if spec.Config != nil {
		if raw, present := spec.Config["allowed"]; present && raw != nil {
			allowed, err := allowedOf(raw)
			if err != nil {
				return nil, err
			}
			if !identityAllowed(user, allowed) {
				return nil, fmt.Errorf("identity %q is not in allowed list", user.ID)
			}
		}
	}
	if state != nil && state.SetRunVar != nil {
		roles, err := json.Marshal(user.Roles)
		if err != nil {
			return nil, err
		}
		state.SetRunVar("actor_id", user.ID)
		state.SetRunVar("actor_name", user.Name)
		state.SetRunVar("actor_roles", string(roles))
	}
	return map[string]any{"ok": true, "id": user.ID, "name": user.Name, "roles": user.Roles}, nil
}

// resolve 解析步骤配置或运行密钥中的令牌并完成身份校验。
func (s step) resolve(ctx context.Context, spec contract.StepSpec, state *contract.StepState) (*Identity, error) {
	token := ""
	if spec.Config != nil {
		if raw := spec.Config["token"]; raw != nil {
			var secrets contract.ValueResolver
			if state != nil {
				secrets = state.Secrets
			}
			resolved, err := contract.ResolveSecrets(ctx, raw, secrets)
			if err != nil {
				return nil, err
			}
			token, _ = resolved.(string)
		}
	}
	if token == "" && state != nil && state.Secrets != nil {
		token, _ = state.Secrets.Get(ctx, "runner", "token")
	}
	if strings.TrimSpace(token) == "" {
		return nil, fmt.Errorf("token is required")
	}
	issuer, capacity, err := ticketExpect(spec)
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(strings.TrimSpace(token), SignedContextPrefix) {
		pipeName, inputs := stepRequest(ctx, state)
		if pipeName == "" {
			return nil, fmt.Errorf("unauthorized")
		}
		verify := signedContextVerify(s.provider, issuer, capacity)
		if verify == nil {
			return nil, fmt.Errorf("unauthorized")
		}
		if id, err := verify(token, pipeName, inputs); err == nil && id != nil {
			return id, nil
		}
		// 调用链回退保持 #169 行为：当前流水线不匹配时，再按引擎写入的祖先帧验签。
		for _, frame := range contract.CallChainFromContext(ctx) {
			if id, err := verify(token, frame.Pipeline, frame.Inputs); err == nil && id != nil {
				return id, nil
			}
		}
		return nil, fmt.Errorf("unauthorized")
	}
	id, err := s.provider.VerifyToken(token)
	if err != nil {
		return nil, err
	}
	// 原始静态/OAuth 令牌视为网关以请求人身份出示，再与步骤声明做同样比对。
	if !rawTicketMatches(issuer, capacity) {
		return nil, fmt.Errorf("unauthorized")
	}
	return id, nil
}

// rawTicketMatches 把原始令牌固定看成 issuer=gateway、capacity=requester。
// 未声明时期望 requester，因此现有静态/OAuth 路径保持通过。
func rawTicketMatches(issuer, capacity string) bool {
	wantCapacity := strings.TrimSpace(capacity)
	if wantCapacity == "" {
		wantCapacity = "requester"
	}
	if wantCapacity != "requester" {
		return false
	}
	if wantIssuer := strings.TrimSpace(issuer); wantIssuer != "" && wantIssuer != "gateway" {
		return false
	}
	return true
}

// ticketExpect 读取 auth.verify 声明的期望签名身份与可选签发方。
// 未声明时返回空串，由验签实现默认要求 requester。
func ticketExpect(spec contract.StepSpec) (issuer, capacity string, err error) {
	if spec.Config == nil {
		return "", "", nil
	}
	if raw, present := spec.Config["capacity"]; present && raw != nil {
		s, ok := raw.(string)
		if !ok {
			return "", "", fmt.Errorf("capacity must be a string")
		}
		capacity = strings.TrimSpace(s)
	}
	if raw, present := spec.Config["issuer"]; present && raw != nil {
		s, ok := raw.(string)
		if !ok {
			return "", "", fmt.Errorf("issuer must be a string")
		}
		issuer = strings.TrimSpace(s)
	}
	return issuer, capacity, nil
}

// signedContextVerify 优先走带期望字段的验签。
// 若步骤声明了 capacity 或 issuer，而 Provider 无法核对，则拒绝，避免旧实现绕过签名身份检查。
func signedContextVerify(provider Provider, issuer, capacity string) func(token, pipeline string, inputs map[string]any) (*Identity, error) {
	if verifier, ok := provider.(SignedContextExpectVerifier); ok {
		return func(token, pipeline string, inputs map[string]any) (*Identity, error) {
			return verifier.VerifySignedContextExpect(token, pipeline, inputs, issuer, capacity)
		}
	}
	if issuer != "" || capacity != "" {
		return nil
	}
	if verifier, ok := provider.(SignedContextVerifier); ok {
		return func(token, pipeline string, inputs map[string]any) (*Identity, error) {
			return verifier.VerifySignedContext(token, pipeline, inputs)
		}
	}
	return nil
}

// stepRequest 从运行状态或系统变量中提取当前流水线名与输入参数。
func stepRequest(ctx context.Context, state *contract.StepState) (string, map[string]any) {
	if state == nil {
		return "", nil
	}
	var name string
	inputs := state.Inputs
	if state.Run != nil {
		name = strings.TrimSpace(state.Run.PipelineName)
		if inputs == nil {
			inputs = state.Run.Inputs
		}
	}
	if name == "" && state.Vars != nil {
		name, _ = state.Vars.Get(ctx, "sys", "pipeline")
		name = strings.TrimSpace(name)
	}
	return name, inputs
}

// allowedOf 解析并校验 allowed 配置项中的非空字符串列表。
func allowedOf(v any) ([]string, error) {
	var items []any
	switch raw := v.(type) {
	case []string:
		out := make([]string, 0, len(raw))
		for _, item := range raw {
			if item = strings.TrimSpace(item); item == "" {
				return nil, fmt.Errorf("allowed entries must be non-empty strings")
			}
			out = append(out, item)
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("allowed must be a non-empty list")
		}
		return out, nil
	case []any:
		items = raw
	default:
		return nil, fmt.Errorf("allowed must be a list of strings")
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("allowed must be a non-empty list")
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		s, ok := item.(string)
		if !ok || strings.TrimSpace(s) == "" {
			return nil, fmt.Errorf("allowed entries must be non-empty strings")
		}
		out = append(out, strings.TrimSpace(s))
	}
	return out, nil
}

// identityAllowed 判定用户身份是否命中允许列表。
func identityAllowed(user *Identity, allowed []string) bool {
	for _, item := range allowed {
		if item == "*" || item == user.ID || item == user.Name {
			return true
		}
		if role, ok := strings.CutPrefix(item, "role:"); ok && slices.Contains(user.Roles, strings.TrimSpace(role)) {
			return true
		}
	}
	return false
}
