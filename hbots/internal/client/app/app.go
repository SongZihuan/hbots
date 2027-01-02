package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/SongZihuan/hbots/hbots/internal/client/config"
	clientgw "github.com/SongZihuan/hbots/hbots/internal/client/gateway"
)

// DefaultTimeout 是未显式指定超时时间时的默认客户端 HTTP 超时。
const DefaultTimeout = clientgw.DefaultTimeout

// 稳定的普通用户客户端退出码定义。
const (
	ExitOK           = 0 // 成功
	ExitError        = 1 // 通用失败
	ExitUsage        = 2 // 参数、输入或本地配置错误
	ExitAuth         = 3 // 未登录、凭据失效（401）或权限不足（403）
	ExitUnreachable  = 4 // 服务端不可达、连接失败或超时
	ExitServerFailed = 5 // 服务端或流水线业务返回失败
)

// Error 是携带稳定退出码、错误码与可选 HTTP 状态的客户端业务错误。
type Error struct {
	Code       int
	HTTPStatus int
	ErrCode    string
	Message    string
	Detail     string
	SilentFlag bool
}

// Error 返回错误文案。
func (e *Error) Error() string { return e.Message }

// ExitCode 返回对应的 CLI 退出码。
func (e *Error) ExitCode() int { return e.Code }

// Silent 报告该错误是否已以 JSON 形式输出，调用方无需重复打印 stderr。
func (e *Error) Silent() bool { return e.SilentFlag }

// NewError 构造一个基础的 [*Error]。
func NewError(code int, errCode, msg string) error {
	return &Error{Code: code, ErrCode: errCode, Message: msg}
}

// RuntimeOptions 保存解析普通用户运行时连接参数所需的覆写标志。
type RuntimeOptions struct {
	ConfigPath   string
	URL          string
	URLSet       bool
	Token        string
	TokenSet     bool
	Timeout      time.Duration
	RequireToken bool
}

// ResolveRuntime 按“标志 > 环境变量 > client.yaml”解析并校验服务端地址与用户令牌。
func ResolveRuntime(opts RuntimeOptions) (serverURL, token string, err error) {
	_, serverURL, token, err = config.ResolveClient(opts.ConfigPath, opts.URL, opts.Token)
	if err != nil {
		return "", "", NewError(ExitUsage, "config_error", err.Error())
	}
	if opts.URLSet {
		serverURL = strings.TrimSpace(opts.URL)
	}
	if opts.TokenSet {
		token = strings.TrimSpace(opts.Token)
	}
	cleanURL, err := ValidateServerURL(serverURL)
	if err != nil {
		return "", "", NewError(ExitUsage, "invalid_argument", err.Error())
	}
	if opts.RequireToken && token == "" {
		return "", "", NewError(ExitAuth, "unauthenticated", "未登录或缺少用户凭据：请先运行 hbots client login，或通过 --token / HBOTS_TOKEN 指定")
	}
	return cleanURL, token, nil
}

// ValidateServerURL 校验并规范化服务端执行面地址，禁止包含 userinfo、query 或 fragment。
func ValidateServerURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	p, err := url.Parse(trimmed)
	if err != nil || (p.Scheme != "http" && p.Scheme != "https") || p.Host == "" || p.Hostname() == "" {
		return "", fmt.Errorf("无效的服务端地址：必须为合法的 http:// 或 https:// 地址")
	}
	if p.User != nil {
		return "", fmt.Errorf("无效的服务端地址：不允许包含用户信息（userinfo）")
	}
	if p.RawQuery != "" || p.ForceQuery {
		return "", fmt.Errorf("无效的服务端地址：不允许包含查询参数（query）")
	}
	if p.Fragment != "" || p.RawFragment != "" || strings.Contains(trimmed, "#") {
		return "", fmt.Errorf("无效的服务端地址：不允许包含片段标识（fragment）")
	}
	return strings.TrimRight(trimmed, "/"), nil
}

// ResolveDefaultURL 解析配置文件路径与默认服务端地址，供登录交互提示使用。
func ResolveDefaultURL(configPath string) (cfgPath, defaultURL string, err error) {
	cfgPath, defaultURL, _, err = config.ResolveClient(configPath, "", "")
	if err != nil {
		return "", "", NewError(ExitUsage, "config_error", err.Error())
	}
	return cfgPath, defaultURL, nil
}

// Login 校验并原子保存普通用户客户端配置（0600）。
// saveFn 为 nil 时默认使用 [config.SaveClient]。
func Login(configPath, serverURL, token string, saveFn func(path, serverURL, accessToken string) error) (string, string, error) {
	cfgPath, _, _, err := config.ResolveClient(configPath, "", "")
	if err != nil {
		return "", "", NewError(ExitUsage, "config_error", err.Error())
	}
	cleanURL, err := ValidateServerURL(serverURL)
	if err != nil {
		return "", "", NewError(ExitUsage, "invalid_argument", err.Error())
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return "", "", NewError(ExitUsage, "invalid_argument", "缺少用户凭据：请通过 --token、环境变量 HBOTS_TOKEN 或标准输入提供非空 Token")
	}
	if err := config.CheckWritable(cfgPath); err != nil {
		return "", "", NewError(ExitUsage, "config_error", fmt.Sprintf("检查客户端配置路径失败：%v", err))
	}
	if saveFn == nil {
		saveFn = config.SaveClient
	}
	if err := saveFn(cfgPath, cleanURL, token); err != nil {
		return "", "", NewError(ExitUsage, "config_error", fmt.Sprintf("保存客户端配置失败：%v", err))
	}
	return cfgPath, cleanURL, nil
}

// Logout 清除本地客户端配置文件中的用户访问令牌。
func Logout(configPath string) (cfgPath string, cleared bool, err error) {
	cfgPath, err = config.ResolvePath(configPath)
	if err != nil {
		return "", false, NewError(ExitUsage, "config_error", fmt.Sprintf("解析客户端配置路径失败：%v", err))
	}
	cleared, err = config.ClearClient(cfgPath)
	if err != nil {
		return "", false, NewError(ExitUsage, "config_error", fmt.Sprintf("清除用户凭据失败：%v", err))
	}
	return cfgPath, cleared, nil
}

// HealthResult 描述健康检查结果。
type HealthResult struct {
	ServerURL  string `json:"server_url"`
	HTTPStatus int    `json:"http_status"`
	Status     string `json:"status"`
}

// Health 调用服务端 GET /healthz 检查可用性。
func Health(ctx context.Context, opts RuntimeOptions) (HealthResult, error) {
	opts.RequireToken = false
	serverURL, _, err := ResolveRuntime(opts)
	if err != nil {
		return HealthResult{}, err
	}
	resp, reqErr := clientgw.New(clientgw.Config{BaseURL: serverURL, Timeout: opts.Timeout}).Healthz(ctx)
	if reqErr != nil {
		return HealthResult{}, ClassifyHTTPError(serverURL, "", reqErr)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return HealthResult{}, NewError(ExitServerFailed, "server_error", "服务端健康检查返回异常状态")
	}
	status := "ok"
	var body struct {
		Status string `json:"status"`
	}
	if json.Unmarshal(resp.Body, &body) == nil && strings.TrimSpace(body.Status) != "" {
		status = strings.TrimSpace(body.Status)
	}
	return HealthResult{ServerURL: serverURL, HTTPStatus: resp.StatusCode, Status: status}, nil
}

// ExecResult 描述单次 query/cmd 调用的结构化结果与脱敏原始 JSON 文本。
type ExecResult struct {
	Pipeline   string          `json:"pipeline"`
	HTTPStatus int             `json:"http_status"`
	RunID      string          `json:"run_id,omitempty"`
	Status     string          `json:"status,omitempty"`
	Output     json.RawMessage `json:"output,omitempty"`
	RawBody    string          `json:"-"`
}

// Exec 调用服务端 /v1/query 或 /v1/command 执行指定流水线。
func Exec(ctx context.Context, opts RuntimeOptions, isQuery bool, pipeline string, inputs map[string]any) (ExecResult, error) {
	opts.RequireToken = true
	serverURL, token, err := ResolveRuntime(opts)
	if err != nil {
		return ExecResult{}, err
	}
	cl := clientgw.New(clientgw.Config{BaseURL: serverURL, Token: token, Timeout: opts.Timeout})
	var resp *clientgw.Response
	if isQuery {
		resp, err = cl.Query(ctx, pipeline, inputs)
	} else {
		resp, err = cl.Command(ctx, pipeline, inputs)
	}
	if err != nil {
		return ExecResult{}, ClassifyHTTPError(serverURL, token, err)
	}
	if resp == nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ExecResult{}, NewError(ExitServerFailed, "server_error", "服务端返回异常响应")
	}
	body := redactSecret(clientJSONBody(resp), token)
	var data ExecResult
	_ = json.Unmarshal([]byte(body), &data)
	if strings.EqualFold(strings.TrimSpace(data.Status), "failed") {
		return ExecResult{}, &Error{
			Code:       ExitServerFailed,
			HTTPStatus: resp.StatusCode,
			ErrCode:    "pipeline_failed",
			Message:    fmt.Sprintf("流水线执行失败（%s，status=%s）", pipeline, data.Status),
			Detail:     body,
		}
	}
	data.Pipeline = pipeline
	data.HTTPStatus = resp.StatusCode
	data.RawBody = body
	return data, nil
}

// ClassifyHTTPError 将底层 client/gateway 错误映射为稳定的客户端退出码与脱敏中文提示。
func ClassifyHTTPError(serverURL, token string, err error) error {
	var apiErr *clientgw.APIError
	if !errors.As(err, &apiErr) {
		return NewError(ExitUnreachable, "unreachable", fmt.Sprintf("无法连接服务端（%s）：%s", serverURL, redactSecret(err.Error(), token)))
	}
	var e struct {
		Error string `json:"error"`
	}
	detail := strings.TrimSpace(string(apiErr.Body))
	if json.Unmarshal(apiErr.Body, &e) == nil && strings.TrimSpace(e.Error) != "" {
		detail = strings.TrimSpace(e.Error)
	}
	detail = redactSecret(detail, token)
	code, errCode, msg := ExitServerFailed, "server_error", fmt.Sprintf("服务端返回失败（HTTP %d）：%s", apiErr.StatusCode, detail)
	switch apiErr.StatusCode {
	case http.StatusUnauthorized:
		code, errCode, msg = ExitAuth, "unauthorized", "认证失败（HTTP 401）：用户凭据无效或已失效，请重新执行 hbots client login"
	case http.StatusForbidden:
		if strings.Contains(strings.ToLower(detail), "unauthorized") {
			code, errCode, msg = ExitAuth, "unauthorized", "认证失败（HTTP 403）：用户凭据无效或已失效，请重新执行 hbots client login"
		} else {
			code, errCode, msg = ExitAuth, "forbidden", "权限不足（HTTP 403）：当前用户凭据无权执行该操作"
		}
	case http.StatusNotFound:
		errCode, msg = "not_found", fmt.Sprintf("目标流水线或资源不存在（HTTP 404）：%s", detail)
	case http.StatusBadRequest:
		errCode, msg = "bad_request", fmt.Sprintf("服务端拒绝请求（HTTP 400）：%s", detail)
	case http.StatusConflict:
		errCode, msg = "conflict", fmt.Sprintf("操作冲突（HTTP 409）：%s", detail)
	case http.StatusTooManyRequests:
		errCode, msg = "rate_limited", fmt.Sprintf("请求超出调用限制（HTTP 429）：%s", detail)
	}
	return &Error{Code: code, HTTPStatus: apiErr.StatusCode, ErrCode: errCode, Message: msg, Detail: detail}
}

// clientJSONBody 提取并确保响应体为合法 JSON 文本。
func clientJSONBody(resp *clientgw.Response) string {
	body := strings.TrimSpace(string(resp.Body))
	if body == "" {
		return "{}"
	}
	if json.Valid([]byte(body)) {
		return body
	}
	wrapped, _ := json.Marshal(map[string]any{"status_code": resp.StatusCode, "body": body})
	return string(wrapped)
}

// redactSecret 将文本中出现的敏感令牌替换为脱敏占位符。
func redactSecret(s, secret string) string {
	if secret = strings.TrimSpace(secret); secret == "" {
		return s
	}
	return strings.ReplaceAll(s, secret, "<redacted>")
}

// EffectiveConfigOverride 返回需要显式透传给子进程或自启配置的配置文件绝对路径；
// 若与默认 ~/.hbots/client.yaml 一致则返回空串。
func EffectiveConfigOverride(explicit string) string {
	if p := strings.TrimSpace(explicit); p != "" {
		return absIfSet(p)
	}
	envPath := strings.TrimSpace(os.Getenv("HBOTS_CONFIG"))
	if envPath == "" {
		return ""
	}
	absEnv := absIfSet(envPath)
	if home, err := os.UserHomeDir(); err == nil {
		defPath := absIfSet(home + string(os.PathSeparator) + ".hbots" + string(os.PathSeparator) + config.DefaultFileName)
		if absEnv == defPath {
			return ""
		}
	}
	return absEnv
}

// ResolveConfigPath 按 --config > HBOTS_CONFIG > ~/.hbots/client.yaml 解析客户端配置文件路径。
func ResolveConfigPath(explicit string) (string, error) {
	return config.ResolvePath(explicit)
}

// CheckConfig 读取并校验普通用户客户端配置文件（保留 os.IsNotExist 等原始错误）。
func CheckConfig(path string) error {
	_, err := config.Load(path)
	return err
}

// ResolveConfiguredURL 按“HBOTS_URL > client.yaml”返回配置的服务端执行面地址。
func ResolveConfiguredURL(cfgPath string) string {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		cfg = config.Config{}
	}
	return strings.TrimRight(firstNonEmpty(os.Getenv("HBOTS_URL"), cfg.GatewayURL), "/")
}

// firstNonEmpty 返回参数列表中首个去除空白后非空的字符串。
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
