package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/mattn/go-isatty"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"golang.org/x/term"

	clientapp "github.com/SongZihuan/hbots/hbots/internal/client/app"
)

// 供单元测试覆写的包级接缝变量。
var (
	isTerminal       = isatty.IsTerminal
	readPassword     = term.ReadPassword
	saveClientConfig func(path, serverURL, accessToken string) error
)

// hbots client 子命令的稳定退出码常量。
const (
	ExitOK           = clientapp.ExitOK
	ExitError        = clientapp.ExitError
	ExitUsage        = clientapp.ExitUsage
	ExitAuth         = clientapp.ExitAuth
	ExitUnreachable  = clientapp.ExitUnreachable
	ExitServerFailed = clientapp.ExitServerFailed
)

// cliError 复导出客户端业务错误类型。
type cliError = clientapp.Error

// errCLI 构造携带稳定退出码与错误码的客户端错误。
func errCLI(code int, errCode, msg string) error {
	return clientapp.NewError(code, errCode, msg)
}

// clientEnvelope 是 --json 模式下的统一输出信封结构。
type clientEnvelope struct {
	OK       bool           `json:"ok"`
	Command  string         `json:"command"`
	ExitCode int            `json:"exit_code"`
	Data     any            `json:"data,omitempty"`
	Error    *clientErrBody `json:"error,omitempty"`
}

// clientErrBody 描述 --json 模式输出中的错误明细字段。
type clientErrBody struct {
	Code       string `json:"code"`
	Message    string `json:"message"`
	HTTPStatus int    `json:"http_status,omitempty"`
	Detail     string `json:"detail,omitempty"`
}

// clientFlags 保存 hbots client 及其子命令的持久标志值。
type clientFlags struct {
	configPath, url, token string
	timeout                time.Duration
	jsonOut                bool
}

// runtimeOpts 将命令行标志转换为客户端运行时解析参数。
func (f *clientFlags) runtimeOpts(c *cobra.Command, requireToken bool) clientapp.RuntimeOptions {
	return clientapp.RuntimeOptions{
		ConfigPath:   f.configPath,
		URL:          f.url,
		URLSet:       flagChanged(c, "url"),
		Token:        f.token,
		TokenSet:     flagChanged(c, "token"),
		Timeout:      f.timeout,
		RequireToken: requireToken,
	}
}

// newClientCmd 构造 `hbots client` 命令树。
func newClientCmd() *cobra.Command {
	f := &clientFlags{timeout: clientapp.DefaultTimeout}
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
	cmd.PersistentFlags().StringVarP(&f.configPath, "config", "c", "", "普通用户客户端配置路径（默认 ~/.hbots/client.yaml，可用 HBOTS_CONFIG 覆盖）")
	cmd.PersistentFlags().StringVar(&f.url, "url", "", "服务端地址（优先级高于 HBOTS_URL 与配置文件）")
	cmd.PersistentFlags().StringVar(&f.token, "token", "", "普通用户 Token（优先级高于 HBOTS_TOKEN 与配置文件）")
	cmd.PersistentFlags().DurationVar(&f.timeout, "timeout", f.timeout, "HTTP 请求超时时间")
	cmd.PersistentFlags().BoolVar(&f.jsonOut, "json", false, "以结构稳定的 JSON 格式输出结果与错误")
	cmd.SetFlagErrorFunc(func(c *cobra.Command, err error) error {
		return f.emitError(c, c.Name(), errCLI(ExitUsage, "invalid_argument", fmt.Sprintf("参数错误：%v", err)))
	})
	cmd.AddCommand(
		&cobra.Command{Use: "login", Short: "保存服务端地址与普通用户凭据到客户端配置（0600）", Args: cobra.ArbitraryArgs, DisableFlagParsing: true, RunE: f.run("login", f.doLogin)},
		&cobra.Command{Use: "logout", Short: "清除本地保存的普通用户凭据", Args: cobra.ArbitraryArgs, DisableFlagParsing: true, RunE: f.run("logout", f.doLogout)},
		&cobra.Command{Use: "health", Short: "调用 /healthz 检查服务端可用性", Args: cobra.ArbitraryArgs, DisableFlagParsing: true, RunE: f.run("health", f.doHealth)},
		newClientExecCmd(f, true),
		newClientExecCmd(f, false),
		newClientDaemonCmd(f),
		newClientTUICmd(f),
	)
	return cmd
}

// newClientExecCmd 构造 `hbots client query` 或 `hbots client cmd` 子命令。
func newClientExecCmd(f *clientFlags, isQuery bool) *cobra.Command {
	name, short := "cmd", "调用 /v1/command 发送命令流水线"
	if isQuery {
		name, short = "query", "调用 /v1/query 发起查询流水线"
	}
	var input, inputFile string
	cmd := &cobra.Command{
		Use: name + " <pipeline>", Short: short, Args: cobra.ArbitraryArgs,
		DisableFlagParsing: true,
		RunE: f.run(name, func(c *cobra.Command, args []string) (any, string, error) {
			return f.doExec(c, args, name, isQuery, input, inputFile)
		}),
	}
	cmd.Flags().StringVar(&input, "input", "", "流水线输入参数（JSON 对象）")
	cmd.Flags().StringVar(&inputFile, "input-file", "", "流水线输入参数 JSON 文件路径（传 - 表示 stdin）")
	return cmd
}

// run 包装子命令执行函数以统一处理标志解析、JSON 信封与错误输出。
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

// parseFlags 解析当前子命令参数并在失败时按需扫描 --json 标志输出结构化错误。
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

// scanJSONFlag 在参数解析失败前预先扫描原始参数中的 --json 标志值。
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

// emitError 在 --json 模式下输出错误信封并标记静默避免重复打印 stderr。
func (f *clientFlags) emitError(c *cobra.Command, subcmd string, err error) error {
	var ce *cliError
	if !errors.As(err, &ce) {
		ce = &cliError{Code: ExitError, ErrCode: "error", Message: err.Error()}
	}
	if f.jsonOut {
		if raw, merr := json.Marshal(clientEnvelope{
			OK: false, Command: subcmd, ExitCode: ce.Code,
			Error: &clientErrBody{Code: ce.ErrCode, Message: ce.Message, HTTPStatus: ce.HTTPStatus, Detail: ce.Detail},
		}); merr == nil {
			_, _ = fmt.Fprintln(c.OutOrStdout(), string(raw))
		}
	}
	ce.SilentFlag = f.jsonOut
	return ce
}

// doLogin 执行 `hbots client login` 逻辑。
func (f *clientFlags) doLogin(c *cobra.Command, args []string) (any, string, error) {
	if len(args) > 0 {
		return nil, "", errCLI(ExitUsage, "invalid_argument", "login 不接受位置参数，请使用 --url / --token 或标准输入")
	}
	_, defaultURL, err := clientapp.ResolveDefaultURL(f.configPath)
	if err != nil {
		return nil, "", err
	}
	serverURL, token, err := f.resolveLoginInput(c, defaultURL)
	if err != nil {
		return nil, "", errCLI(ExitUsage, "invalid_argument", err.Error())
	}
	cfgPath, cleanURL, err := clientapp.Login(f.configPath, serverURL, token, saveClientConfig)
	if err != nil {
		return nil, "", err
	}
	return map[string]any{"config_path": cfgPath, "server_url": cleanURL},
		fmt.Sprintf("登录成功：已保存服务端地址（%s）与用户凭据到 %s（权限 0600）", cleanURL, cfgPath), nil
}

// doLogout 执行 `hbots client logout` 逻辑。
func (f *clientFlags) doLogout(_ *cobra.Command, args []string) (any, string, error) {
	if len(args) > 0 {
		return nil, "", errCLI(ExitUsage, "invalid_argument", "logout 不接受位置参数")
	}
	cfgPath, cleared, err := clientapp.Logout(f.configPath)
	if err != nil {
		return nil, "", err
	}
	msg := fmt.Sprintf("本地未保存用户凭据（%s）", cfgPath)
	if cleared {
		msg = fmt.Sprintf("已清除本地保存的用户凭据：%s", cfgPath)
	}
	return map[string]any{"config_path": cfgPath, "cleared": cleared}, msg, nil
}

// doHealth 执行 `hbots client health` 逻辑。
func (f *clientFlags) doHealth(c *cobra.Command, args []string) (any, string, error) {
	if len(args) > 0 {
		return nil, "", errCLI(ExitUsage, "invalid_argument", "health 不接受位置参数")
	}
	res, err := clientapp.Health(c.Context(), f.runtimeOpts(c, false))
	if err != nil {
		return nil, "", err
	}
	return res, fmt.Sprintf("服务端可用（%s，status=%s）", res.ServerURL, res.Status), nil
}

// doExec 执行 `hbots client query` 或 `hbots client cmd` 流水线调用。
func (f *clientFlags) doExec(c *cobra.Command, args []string, name string, isQuery bool, input, inputFile string) (any, string, error) {
	if len(args) != 1 || strings.TrimSpace(args[0]) == "" {
		return nil, "", errCLI(ExitUsage, "invalid_argument", fmt.Sprintf("请指定流水线名称，例如：hbots client %s <pipeline>", name))
	}
	pipeline := strings.TrimSpace(args[0])
	inputs, err := parseJSONInputs(c, input, inputFile)
	if err != nil {
		return nil, "", errCLI(ExitUsage, "invalid_argument", err.Error())
	}
	res, err := clientapp.Exec(c.Context(), f.runtimeOpts(c, true), isQuery, pipeline, inputs)
	if err != nil {
		return nil, "", err
	}
	return res, res.RawBody, nil
}

// resolveLoginInput 从标志、环境变量、终端交互或标准输入读取登录地址与令牌。
func (f *clientFlags) resolveLoginInput(c *cobra.Command, defaultURL string) (string, string, error) {
	urlSet, tokSet := flagChanged(c, "url"), flagChanged(c, "token")
	serverURL, token := defaultURL, strings.TrimSpace(os.Getenv("HBOTS_TOKEN"))
	if urlSet {
		serverURL = strings.TrimSpace(f.url)
	}
	if tokSet {
		token = strings.TrimSpace(f.token)
	} else if token == "" {
		if inFile, ok := c.InOrStdin().(*os.File); ok && isTerminal(inFile.Fd()) {
			if !urlSet && strings.TrimSpace(os.Getenv("HBOTS_URL")) == "" {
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
	cleanURL, err := clientapp.ValidateServerURL(serverURL)
	if err != nil {
		return "", "", err
	}
	if token == "" {
		return "", "", fmt.Errorf("缺少用户凭据：请通过 --token、环境变量 HBOTS_TOKEN 或标准输入提供非空 Token")
	}
	return cleanURL, token, nil
}

// parseJSONInputs 从 --input 或 --input-file（含 stdin）解析并校验 JSON 对象参数。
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

// readLineUnbuffered 以单字节无缓冲方式从终端读取一行文本，避免预读吞掉后续输入。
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

// flagChanged 报告指定名称的标志是否在命令行中被显式传入。
func flagChanged(c *cobra.Command, name string) bool {
	return c != nil && c.Flag(name) != nil && c.Flag(name).Changed
}
