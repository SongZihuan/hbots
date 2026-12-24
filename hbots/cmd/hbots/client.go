package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/mattn/go-isatty"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"golang.org/x/term"

	"github.com/SongZihuan/hbots/hbots/internal/client/config"
	"github.com/SongZihuan/hbots/hbots/internal/client/httpapi"
)

// Package-level seams overridden in unit tests.
var (
	isTerminal       = isatty.IsTerminal
	readPassword     = term.ReadPassword
	saveClientConfig = config.SaveClient
)

// Stable CLI exit codes for hbots client.
const (
	ExitOK           = 0 // 成功
	ExitError        = 1 // 通用失败
	ExitUsage        = 2 // 参数、输入或本地配置错误
	ExitAuth         = 3 // 未登录、凭据失效（401）或权限不足（403）
	ExitUnreachable  = 4 // 服务端不可达、连接失败或超时
	ExitServerFailed = 5 // 服务端或流水线业务返回失败
)

type cliError struct {
	code, httpStatus     int
	errCode, msg, detail string
	silent               bool
}

func (e *cliError) Error() string { return e.msg }
func (e *cliError) ExitCode() int { return e.code }
func (e *cliError) Silent() bool  { return e.silent }

func errCLI(code int, errCode, msg string) error {
	return &cliError{code: code, errCode: errCode, msg: msg}
}

type clientEnvelope struct {
	OK       bool           `json:"ok"`
	Command  string         `json:"command"`
	ExitCode int            `json:"exit_code"`
	Data     any            `json:"data,omitempty"`
	Error    *clientErrBody `json:"error,omitempty"`
}

type clientErrBody struct {
	Code       string `json:"code"`
	Message    string `json:"message"`
	HTTPStatus int    `json:"http_status,omitempty"`
	Detail     string `json:"detail,omitempty"`
}

type clientFlags struct {
	configPath, url, token string
	timeout                time.Duration
	jsonOut                bool
}

func newClientCmd() *cobra.Command {
	f := &clientFlags{timeout: httpapi.DefaultTimeout}
	cmd := &cobra.Command{
		Use:                "client",
		Short:              "普通用户执行面客户端命令行（login / logout / health / query / cmd / daemon / tui）",
		Args:               cobra.ArbitraryArgs,
		DisableFlagParsing: true,
		RunE: func(c *cobra.Command, rawArgs []string) error {
			args, shownHelp, err := f.parseFlags(c, rawArgs, c.Name())
			if err != nil || shownHelp {
				return err
			}
			if len(args) > 0 {
				return f.emitError(c, c.Name(), errCLI(ExitUsage, "invalid_argument", fmt.Sprintf("未知子命令 %q，请运行 hbots client --help 查看可用子命令", args[0])))
			}
			return c.Help()
		},
	}
	cmd.PersistentFlags().StringVarP(&f.configPath, "config", "c", "", "共享客户端配置路径（默认 ~/.hbots/config.yaml，可用 HBOTS_CONFIG 覆盖）")
	cmd.PersistentFlags().StringVar(&f.url, "url", "", "服务端地址（优先级高于 HBOTS_URL / BOTGATE_URL 与配置文件）")
	cmd.PersistentFlags().StringVar(&f.token, "token", "", "普通用户 Token（优先级高于 HBOTS_TOKEN / BOTGATE_TOKEN 与配置文件）")
	cmd.PersistentFlags().DurationVar(&f.timeout, "timeout", f.timeout, "HTTP 请求超时时间")
	cmd.PersistentFlags().BoolVar(&f.jsonOut, "json", false, "以结构稳定的 JSON 格式输出结果与错误")
	cmd.SetFlagErrorFunc(func(c *cobra.Command, err error) error {
		return f.emitError(c, c.Name(), errCLI(ExitUsage, "invalid_argument", fmt.Sprintf("参数错误：%v", err)))
	})
	cmd.AddCommand(
		&cobra.Command{Use: "login", Short: "保存服务端地址与普通用户凭据到共享配置（0600）", Args: cobra.ArbitraryArgs, DisableFlagParsing: true, RunE: f.run("login", f.doLogin)},
		&cobra.Command{Use: "logout", Short: "清除本地保存的普通用户凭据（保留 ops 等其他配置）", Args: cobra.ArbitraryArgs, DisableFlagParsing: true, RunE: f.run("logout", f.doLogout)},
		&cobra.Command{Use: "health", Short: "调用 /healthz 检查服务端可用性", Args: cobra.ArbitraryArgs, DisableFlagParsing: true, RunE: f.run("health", f.doHealth)},
		newClientExecCmd(f, true),
		newClientExecCmd(f, false),
		newClientDaemonCmd(f),
		newClientTUICmd(f),
	)
	return cmd
}

func newClientExecCmd(f *clientFlags, isQuery bool) *cobra.Command {
	name, short, aliases := "cmd", "调用 /v1/command 发送命令流水线", []string{"command"}
	if isQuery {
		name, short, aliases = "query", "调用 /v1/query 发起查询流水线", nil
	}
	var input, inputFile string
	cmd := &cobra.Command{
		Use: name + " <pipeline>", Aliases: aliases, Short: short, Args: cobra.ArbitraryArgs,
		DisableFlagParsing: true,
		RunE: f.run(name, func(c *cobra.Command, args []string) (any, string, error) {
			return f.doExec(c, args, name, isQuery, input, inputFile)
		}),
	}
	cmd.Flags().StringVar(&input, "input", "", "流水线输入参数（JSON 对象）")
	cmd.Flags().StringVar(&inputFile, "input-file", "", "流水线输入参数 JSON 文件路径（传 - 表示 stdin）")
	return cmd
}

func (f *clientFlags) run(name string, fn func(*cobra.Command, []string) (any, string, error)) func(*cobra.Command, []string) error {
	return func(c *cobra.Command, rawArgs []string) error {
		args, shownHelp, err := f.parseFlags(c, rawArgs, name)
		if err != nil || shownHelp {
			return err
		}
		data, text, err := fn(c, args)
		if err != nil {
			return f.emitError(c, name, err)
		}
		if f.jsonOut {
			raw, merr := json.Marshal(clientEnvelope{OK: true, Command: name, ExitCode: ExitOK, Data: data})
			if merr != nil {
				return merr
			}
			_, merr = fmt.Fprintln(c.OutOrStdout(), string(raw))
			return merr
		}
		_, _ = fmt.Fprintln(c.OutOrStdout(), text)
		return nil
	}
}

func (f *clientFlags) parseFlags(c *cobra.Command, rawArgs []string, name string) ([]string, bool, error) {
	c.DisableFlagParsing = false
	err := c.ParseFlags(rawArgs)
	c.DisableFlagParsing = true
	if err != nil {
		if seen, val := scanJSONFlag(rawArgs, c.Flags()); seen {
			f.jsonOut = val
		}
		return nil, false, f.emitError(c, name, errCLI(ExitUsage, "invalid_argument", fmt.Sprintf("参数错误：%v", err)))
	}
	if help, _ := c.Flags().GetBool("help"); help {
		return nil, true, c.Help()
	}
	return c.Flags().Args(), false, nil
}

func scanJSONFlag(args []string, flags *pflag.FlagSet) (seen bool, val bool) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		if arg == "--json" {
			seen, val = true, true
			continue
		}
		if strings.HasPrefix(arg, "--json=") {
			if b, err := strconv.ParseBool(arg[len("--json="):]); err == nil {
				seen, val = true, b
			}
			continue
		}
		if strings.HasPrefix(arg, "--") && !strings.Contains(arg, "=") {
			if fl := flags.Lookup(arg[2:]); fl != nil && fl.NoOptDefVal == "" {
				i++
			}
			continue
		}
		if strings.HasPrefix(arg, "-") && len(arg) == 2 && !strings.Contains(arg, "=") {
			if fl := flags.ShorthandLookup(arg[1:]); fl != nil && fl.NoOptDefVal == "" {
				i++
			}
		}
	}
	return seen, val
}

func (f *clientFlags) emitError(c *cobra.Command, subcmd string, err error) error {
	var ce *cliError
	if !errors.As(err, &ce) {
		ce = &cliError{code: ExitError, errCode: "error", msg: err.Error()}
	}
	if f.jsonOut {
		if raw, merr := json.Marshal(clientEnvelope{
			OK: false, Command: subcmd, ExitCode: ce.code,
			Error: &clientErrBody{Code: ce.errCode, Message: ce.msg, HTTPStatus: ce.httpStatus, Detail: ce.detail},
		}); merr == nil {
			_, _ = fmt.Fprintln(c.OutOrStdout(), string(raw))
		}
	}
	ce.silent = f.jsonOut
	return ce
}

func (f *clientFlags) doLogin(c *cobra.Command, args []string) (any, string, error) {
	if len(args) > 0 {
		return nil, "", errCLI(ExitUsage, "invalid_argument", "login 不接受位置参数，请使用 --url / --token 或标准输入")
	}
	cfgPath, defaultURL, _, err := config.ResolveClient(f.configPath, "", "")
	if err != nil {
		return nil, "", errCLI(ExitUsage, "config_error", err.Error())
	}
	serverURL, token, err := f.resolveLoginInput(c, defaultURL)
	if err != nil {
		return nil, "", errCLI(ExitUsage, "invalid_argument", err.Error())
	}
	if err := config.CheckWritable(cfgPath); err != nil {
		return nil, "", errCLI(ExitUsage, "config_error", fmt.Sprintf("检查客户端配置路径失败：%v", err))
	}
	if err := saveClientConfig(cfgPath, serverURL, token); err != nil {
		return nil, "", errCLI(ExitUsage, "config_error", fmt.Sprintf("保存客户端配置失败：%v", err))
	}
	return map[string]any{"config_path": cfgPath, "server_url": serverURL},
		fmt.Sprintf("登录成功：已保存服务端地址（%s）与用户凭据到 %s（权限 0600）", serverURL, cfgPath), nil
}

func (f *clientFlags) doLogout(_ *cobra.Command, args []string) (any, string, error) {
	if len(args) > 0 {
		return nil, "", errCLI(ExitUsage, "invalid_argument", "logout 不接受位置参数")
	}
	cfgPath, err := config.ResolvePath(f.configPath)
	if err != nil {
		return nil, "", errCLI(ExitUsage, "config_error", fmt.Sprintf("解析客户端配置路径失败：%v", err))
	}
	cleared, err := config.ClearClient(cfgPath)
	if err != nil {
		return nil, "", errCLI(ExitUsage, "config_error", fmt.Sprintf("清除用户凭据失败：%v", err))
	}
	msg := fmt.Sprintf("本地未保存用户凭据（%s）", cfgPath)
	if cleared {
		msg = fmt.Sprintf("已清除本地保存的用户凭据：%s", cfgPath)
	}
	return map[string]any{"config_path": cfgPath, "cleared": cleared}, msg, nil
}

func (f *clientFlags) doHealth(c *cobra.Command, args []string) (any, string, error) {
	if len(args) > 0 {
		return nil, "", errCLI(ExitUsage, "invalid_argument", "health 不接受位置参数")
	}
	serverURL, _, err := f.resolveRuntime(c, false)
	if err != nil {
		return nil, "", err
	}
	resp, reqErr := httpapi.New(httpapi.Config{BaseURL: serverURL, Timeout: f.timeout}).Healthz(c.Context())
	if reqErr != nil {
		return nil, "", classifyHTTPError(serverURL, "", reqErr)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", errCLI(ExitServerFailed, "server_error", "服务端健康检查返回异常状态")
	}
	status := "ok"
	var body struct {
		Status string `json:"status"`
	}
	if json.Unmarshal(resp.Body, &body) == nil && strings.TrimSpace(body.Status) != "" {
		status = strings.TrimSpace(body.Status)
	}
	return map[string]any{"server_url": serverURL, "http_status": resp.StatusCode, "status": status},
		fmt.Sprintf("服务端可用（%s，status=%s）", serverURL, status), nil
}

func (f *clientFlags) doExec(c *cobra.Command, args []string, name string, isQuery bool, input, inputFile string) (any, string, error) {
	if len(args) != 1 || strings.TrimSpace(args[0]) == "" {
		return nil, "", errCLI(ExitUsage, "invalid_argument", fmt.Sprintf("请指定流水线名称，例如：hbots client %s <pipeline>", name))
	}
	pipeline := strings.TrimSpace(args[0])
	inputs, err := parseJSONInputs(c, input, inputFile)
	if err != nil {
		return nil, "", errCLI(ExitUsage, "invalid_argument", err.Error())
	}
	serverURL, token, err := f.resolveRuntime(c, true)
	if err != nil {
		return nil, "", err
	}
	cl := httpapi.New(httpapi.Config{BaseURL: serverURL, Token: token, Timeout: f.timeout})
	var resp *httpapi.Response
	if isQuery {
		resp, err = cl.Query(c.Context(), pipeline, inputs)
	} else {
		resp, err = cl.Command(c.Context(), pipeline, inputs)
	}
	if err != nil {
		return nil, "", classifyHTTPError(serverURL, token, err)
	}
	if resp == nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", errCLI(ExitServerFailed, "server_error", "服务端返回异常响应")
	}
	body := redactSecret(clientJSONBody(resp), token)
	var data struct {
		Pipeline   string          `json:"pipeline"`
		HTTPStatus int             `json:"http_status"`
		RunID      string          `json:"run_id,omitempty"`
		Status     string          `json:"status,omitempty"`
		Output     json.RawMessage `json:"output,omitempty"`
	}
	_ = json.Unmarshal([]byte(body), &data)
	if strings.EqualFold(strings.TrimSpace(data.Status), "failed") {
		return nil, "", &cliError{code: ExitServerFailed, httpStatus: resp.StatusCode, errCode: "pipeline_failed",
			msg: fmt.Sprintf("流水线执行失败（%s，status=%s）", pipeline, data.Status), detail: body}
	}
	data.Pipeline, data.HTTPStatus = pipeline, resp.StatusCode
	return data, body, nil
}

func (f *clientFlags) resolveLoginInput(c *cobra.Command, defaultURL string) (string, string, error) {
	urlSet, tokSet := flagChanged(c, "url"), flagChanged(c, "token")
	serverURL, token := defaultURL, firstNonEmpty(os.Getenv("HBOTS_TOKEN"), os.Getenv("BOTGATE_TOKEN"))
	if urlSet {
		serverURL = strings.TrimSpace(f.url)
	}
	if tokSet {
		token = strings.TrimSpace(f.token)
	} else if token == "" {
		if inFile, ok := c.InOrStdin().(*os.File); ok && isTerminal(inFile.Fd()) {
			if !urlSet && firstNonEmpty(os.Getenv("HBOTS_URL"), os.Getenv("BOTGATE_URL")) == "" {
				_, _ = fmt.Fprintf(c.ErrOrStderr(), "服务端地址 [%s]: ", defaultURL)
				if line, err := readLineUnbuffered(inFile, 4<<10); err == nil && strings.TrimSpace(line) != "" {
					serverURL = strings.TrimSpace(line)
				}
			}
			_, _ = fmt.Fprint(c.ErrOrStderr(), "用户 Token: ")
			rawTok, err := readPassword(int(inFile.Fd()))
			_, _ = fmt.Fprintln(c.ErrOrStderr())
			if err != nil {
				return "", "", fmt.Errorf("从终端读取用户凭据失败：%w", err)
			}
			token = strings.TrimSpace(string(rawTok))
		} else {
			br := bufio.NewReader(io.LimitReader(c.InOrStdin(), 64<<10))
			raw, err := io.ReadAll(br)
			if err != nil {
				return "", "", fmt.Errorf("从标准输入读取用户凭据失败：%w", err)
			}
			token = strings.TrimSpace(string(raw))
		}
	}
	cleanURL, err := validateServerURL(serverURL)
	if err != nil {
		return "", "", err
	}
	if token == "" {
		return "", "", fmt.Errorf("缺少用户凭据：请通过 --token、环境变量 HBOTS_TOKEN 或标准输入提供非空 Token")
	}
	return cleanURL, token, nil
}

func (f *clientFlags) resolveRuntime(c *cobra.Command, requireToken bool) (string, string, error) {
	return resolveClientRuntime(f.configPath, f.url, flagChanged(c, "url"), f.token, flagChanged(c, "token"), requireToken)
}

func resolveClientRuntime(configPath, urlFlag string, urlSet bool, tokenFlag string, tokenSet bool, requireToken bool) (string, string, error) {
	_, serverURL, token, err := config.ResolveClient(configPath, urlFlag, tokenFlag)
	if err != nil {
		return "", "", errCLI(ExitUsage, "config_error", err.Error())
	}
	if urlSet {
		serverURL = strings.TrimSpace(urlFlag)
	}
	if tokenSet {
		token = strings.TrimSpace(tokenFlag)
	}
	cleanURL, err := validateServerURL(serverURL)
	if err != nil {
		return "", "", errCLI(ExitUsage, "invalid_argument", err.Error())
	}
	if requireToken && token == "" {
		return "", "", errCLI(ExitAuth, "unauthenticated", "未登录或缺少用户凭据：请先运行 hbots client login，或通过 --token / HBOTS_TOKEN 指定")
	}
	return cleanURL, token, nil
}

func classifyHTTPError(serverURL, token string, err error) error {
	var apiErr *httpapi.APIError
	if !errors.As(err, &apiErr) {
		return errCLI(ExitUnreachable, "unreachable", fmt.Sprintf("无法连接服务端（%s）：%s", serverURL, redactSecret(err.Error(), token)))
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
	return &cliError{code: code, httpStatus: apiErr.StatusCode, errCode: errCode, msg: msg, detail: detail}
}

func parseJSONInputs(c *cobra.Command, raw, file string) (map[string]any, error) {
	raw, file = strings.TrimSpace(raw), strings.TrimSpace(file)
	if raw != "" && file != "" {
		return nil, fmt.Errorf("--input 与 --input-file 不能同时使用")
	}
	if file != "" {
		var body []byte
		var err error
		if file == "-" {
			body, err = io.ReadAll(c.InOrStdin())
		} else {
			body, err = os.ReadFile(file)
		}
		if err != nil {
			return nil, fmt.Errorf("读取 --input-file 失败：%w", err)
		}
		raw = strings.TrimSpace(string(body))
	}
	if raw == "" {
		return map[string]any{}, nil
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var inputs map[string]any
	if err := dec.Decode(&inputs); err != nil || inputs == nil {
		return nil, fmt.Errorf("无效的输入参数：必须是合法的 JSON 对象")
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("无效的输入参数：必须是合法的 JSON 对象")
	}
	return inputs, nil
}

func readLineUnbuffered(r io.Reader, maxBytes int) (string, error) {
	var buf []byte
	var one [1]byte
	for len(buf) < maxBytes {
		n, err := r.Read(one[:])
		if n > 0 {
			if one[0] == '\n' {
				return string(buf), nil
			}
			buf = append(buf, one[0])
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return string(buf), nil
			}
			return "", err
		}
	}
	return string(buf), nil
}

func validateServerURL(raw string) (string, error) {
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

func clientJSONBody(resp *httpapi.Response) string {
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

func redactSecret(s, secret string) string {
	if secret = strings.TrimSpace(secret); secret == "" {
		return s
	}
	return strings.ReplaceAll(s, secret, "<redacted>")
}

func flagChanged(c *cobra.Command, name string) bool {
	return c != nil && c.Flag(name) != nil && c.Flag(name).Changed
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
