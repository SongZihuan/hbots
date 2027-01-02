package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"

	clientapp "github.com/SongZihuan/hbots/hbots/internal/client/app"
	opsapp "github.com/SongZihuan/hbots/hbots/internal/ops/app"
	"github.com/SongZihuan/hbots/hbots/internal/server/app"
)

// doctorHealthTimeout 定义诊断命令探测 HTTP 端点的默认超时时间。
const doctorHealthTimeout = 3 * time.Second

// 供诊断单元测试覆写的包级接缝变量。
var (
	doctorGOOS        = runtime.GOOS
	doctorProbeServer = app.Probe
	doctorProbeDaemon = clientapp.ProbeDaemon
	doctorHTTPClient  = &http.Client{Timeout: doctorHealthTimeout}
	doctorLookPath    = exec.LookPath
	doctorExecutable  = os.Executable
)

// doctorCheck 描述单条只读环境诊断结果。
type doctorCheck struct {
	ID      string `json:"id"`
	Status  string `json:"status"`
	Summary string `json:"summary"`
	Detail  string `json:"detail,omitempty"`
	Hint    string `json:"hint,omitempty"`
}

// doctorReport 汇总全部只读环境诊断项及统计计数。
type doctorReport struct {
	OK         bool          `json:"ok"`
	CLIVersion string        `json:"cli_version"`
	Checks     []doctorCheck `json:"checks"`
	Pass       int           `json:"pass"`
	Warn       int           `json:"warn"`
	Fail       int           `json:"fail"`
	Skip       int           `json:"skip"`
}

// doctorOpts 保存 `hbots doctor` 子命令的标志值。
type doctorOpts struct {
	jsonOut                                 bool
	home, config, opsConfig, socket, state string
}

// newDoctorCmd 构造 `hbots doctor` 子命令。
func newDoctorCmd() *cobra.Command {
	opts := doctorOpts{}
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "只读诊断本机 hbots 环境与进程",
		Long:  "只读检查版本一致性、配置与权限、本机服务与 /healthz 连通性，以及 PATH 中的 hbots。不会修改配置，也不会重启进程。\n\n结果分为 pass / warn / fail / skip。全部通过或仅有提示项（warn/skip）时退出码为 0；存在失败项（权限过宽、版本不一致、探测报错、已配置远端不可达等）时退出码非 0。\n\n可用 --home / --config / --socket / --state-file 覆盖探测路径，--json 输出结构化结果。",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runDoctor(cmd.Context(), cmd.OutOrStdout(), opts)
		},
	}
	cmd.Flags().BoolVar(&opts.jsonOut, "json", false, "以 JSON 输出结构化诊断结果")
	cmd.Flags().StringVar(&opts.home, "home", "", "server 数据目录（默认 ~/.hbots/server）")
	cmd.Flags().StringVar(&opts.config, "config", "", "普通用户客户端配置路径（默认 ~/.hbots/client.yaml）")
	cmd.Flags().StringVar(&opts.opsConfig, "ops-config", "", "管理员客户端配置路径（默认 ~/.hbots/ops.yaml）")
	cmd.Flags().StringVar(&opts.socket, "socket", "", "daemon 控制 Socket 路径（默认 ~/.hbots/daemon.sock）")
	cmd.Flags().StringVar(&opts.state, "state-file", "", "daemon 游标状态文件路径（默认 ~/.hbots/daemon-state.json）")
	return cmd
}

// runDoctor 执行环境诊断并按文本或 JSON 输出报告。
func runDoctor(ctx context.Context, out io.Writer, opts doctorOpts) error {
	if ctx == nil {
		ctx = context.Background()
	}
	report := collectDoctor(ctx, opts)
	if opts.jsonOut {
		raw, err := json.Marshal(report)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintln(out, string(raw)); err != nil {
			return err
		}
	} else if err := printDoctor(out, report); err != nil {
		return err
	}
	if report.Fail > 0 {
		return &cliError{Code: ExitError, ErrCode: "doctor_failed", Message: fmt.Sprintf("诊断发现 %d 项失败", report.Fail), SilentFlag: true}
	}
	return nil
}

// collectDoctor 依次采集版本、进程、权限、配置、健康检查与 PATH 诊断项。
func collectDoctor(ctx context.Context, opts doctorOpts) doctorReport {
	home, _ := app.ResolveHome(opts.home)
	cfgPath, _ := clientapp.ResolveConfigPath(opts.config)
	opsCfgPath, _ := opsapp.ResolveConfigPath(opts.opsConfig)
	sock, state, _ := clientapp.ResolveDaemonPaths(opts.socket, opts.state)
	prevHome, prevSock, prevState := updateServerHome, updateDaemonSocket, updateDaemonState
	updateServerHome, updateDaemonSocket, updateDaemonState = opts.home, opts.socket, opts.state
	defer func() {
		updateServerHome, updateDaemonSocket, updateDaemonState = prevHome, prevSock, prevState
	}()
	serverSt, serverErr := doctorProbeServer(ctx, home)
	daemonSt, daemonErr := doctorProbeDaemon(ctx, sock, state, "")
	checks := []doctorCheck{
		checkDoctorVersion("version.server", "hbots server", serverSt.State, serverSt.Version, serverErr, serverRestartHint()),
		checkDoctorVersion("version.daemon", "hbots client daemon", daemonSt.State, daemonSt.Version, daemonErr, doctorDaemonRestartHint(daemonSt, opts, sock, state)),
		checkDoctorService("service.server", "hbots server", serverSt.State, serverErr),
		checkDoctorService("service.daemon", "hbots client daemon", daemonSt.State, daemonErr),
	}
	checks = append(checks, checkDoctorPerms(cfgPath, opsCfgPath, home, sock, state)...)
	checks = append(checks, checkDoctorClientConfig(cfgPath), checkDoctorOpsConfig(opsCfgPath), checkDoctorLocalHealth(ctx, serverSt, serverErr), checkDoctorRemoteHealth(ctx, cfgPath, opsCfgPath), checkDoctorPATH())
	if doctorGOOS == "darwin" && serverErr == nil && (serverSt.State == "running" || serverSt.State == "starting") && !doctorLoopbackAddr(serverSt.Addr) {
		checks = append(checks, doctorCheck{ID: "hint.macos_firewall", Status: "warn", Summary: "macOS 应用防火墙可能拦截非本机访问", Hint: "若其他机器访问超时，请在系统设置中允许 hbots 传入连接"})
	}
	rep := doctorReport{CLIVersion: version, Checks: checks, OK: true}
	for _, c := range checks {
		switch c.Status {
		case "pass":
			rep.Pass++
		case "warn":
			rep.Warn++
		case "fail":
			rep.Fail++
			rep.OK = false
		default:
			rep.Skip++
		}
	}
	return rep
}

// checkDoctorVersion 比对运行中后台进程与当前 CLI 的版本号一致性。
func checkDoctorVersion(id, name, state, running string, probeErr error, hint string) doctorCheck {
	if probeErr != nil {
		return doctorCheck{ID: id, Status: "fail", Summary: name + " 版本探测失败（未视为未运行）", Detail: probeErr.Error()}
	}
	if state != "running" && state != "starting" {
		return doctorCheck{ID: id, Status: "warn", Summary: name + " 未运行，跳过版本对比"}
	}
	if strings.TrimSpace(running) == "" {
		return doctorCheck{ID: id, Status: "fail", Summary: name + " 正在运行但未报告版本，可能仍是旧进程", Hint: hint}
	}
	if updateVersionsEqual(running, version) {
		return doctorCheck{ID: id, Status: "pass", Summary: name + " 版本一致（" + version + "）"}
	}
	return doctorCheck{ID: id, Status: "fail", Summary: fmt.Sprintf("%s 运行版本 %s 与当前 CLI %s 不一致（磁盘已升级但后台仍是旧进程）", name, running, version), Hint: hint}
}

// checkDoctorService 检查后台服务是否处于运行态。
func checkDoctorService(id, name, state string, probeErr error) doctorCheck {
	if probeErr != nil {
		return doctorCheck{ID: id, Status: "fail", Summary: name + " 状态探测失败（未视为未运行）", Detail: probeErr.Error()}
	}
	if state == "running" || state == "starting" {
		return doctorCheck{ID: id, Status: "pass", Summary: name + " 状态 " + state}
	}
	return doctorCheck{ID: id, Status: "warn", Summary: name + " 未运行"}
}

// checkDoctorPerms 在非 Windows 平台上校验配置、数据目录、密钥与套接字权限。
func checkDoctorPerms(cfgPath, opsCfgPath, home, sock, state string) []doctorCheck {
	if doctorGOOS == "windows" {
		return []doctorCheck{{ID: "perm.posix", Status: "skip", Summary: "Windows 跳过 POSIX 权限位检查"}}
	}
	out := []doctorCheck{checkDoctorMode("perm.client_config", cfgPath, false)}
	if _, err := os.Stat(opsCfgPath); err == nil {
		out = append(out, checkDoctorMode("perm.ops_config", opsCfgPath, false))
	}
	if dir := filepath.Dir(cfgPath); filepath.Base(dir) == ".hbots" {
		out = append([]doctorCheck{checkDoctorMode("perm.client_dir", dir, true)}, out...)
	}
	out = append(out,
		checkDoctorMode("perm.server_home", home, true),
		checkDoctorMode("perm.server_config", app.ConfigPath(home, ""), false),
		checkDoctorMode("perm.server_keys", filepath.Join(home, "keys"), true),
	)
	if entries, err := os.ReadDir(filepath.Join(home, "keys")); err == nil {
		for _, e := range entries {
			if !e.IsDir() {
				out = append(out, checkDoctorMode("perm.server_key."+e.Name(), filepath.Join(home, "keys", e.Name()), false))
			}
		}
	}
	if _, err := os.Stat(state); err == nil {
		out = append(out, checkDoctorMode("perm.daemon_state", state, false))
	}
	if _, err := os.Stat(sock); err == nil {
		out = append(out, checkDoctorMode("perm.daemon_socket", sock, false))
	}
	return out
}

// checkDoctorMode 校验单个文件或目录是否未向 group/other 开放权限。
func checkDoctorMode(id, path string, dir bool) doctorCheck {
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return doctorCheck{ID: id, Status: "warn", Summary: "路径不存在：" + path}
		}
		return doctorCheck{ID: id, Status: "fail", Summary: "无法读取权限：" + path, Detail: err.Error()}
	}
	want := "0600"
	if dir {
		want = "0700"
	}
	if info.Mode().Perm()&0o077 != 0 {
		return doctorCheck{ID: id, Status: "fail", Summary: fmt.Sprintf("%s 权限过宽（当前 %04o，要求 %s，不得开放 group/other）", path, info.Mode().Perm(), want), Hint: "chmod " + want + " " + path}
	}
	return doctorCheck{ID: id, Status: "pass", Summary: path + " 权限合规"}
}

// checkDoctorLocalHealth 探测本机运行中服务端的 /healthz 端点。
func checkDoctorLocalHealth(ctx context.Context, st app.Status, probeErr error) doctorCheck {
	if probeErr != nil {
		return doctorCheck{ID: "health.local", Status: "fail", Summary: "本地 /healthz 跳过：server 探测失败（未视为未运行）", Detail: probeErr.Error()}
	}
	if st.State != "running" && st.State != "starting" {
		return doctorCheck{ID: "health.local", Status: "skip", Summary: "本地 server 未运行，跳过 /healthz"}
	}
	if strings.TrimSpace(st.Addr) == "" {
		return doctorCheck{ID: "health.local", Status: "fail", Summary: "本地 server 在运行但未报告监听地址"}
	}
	return probeDoctorHealth(ctx, "health.local", "http://"+app.DialAddr(st.Addr))
}

// checkDoctorClientConfig 检查普通用户客户端配置是否可读且可解析。
func checkDoctorClientConfig(cfgPath string) doctorCheck {
	err := clientapp.CheckConfig(cfgPath)
	if err == nil {
		return doctorCheck{ID: "config.client", Status: "pass", Summary: "客户端配置可读取：" + cfgPath}
	}
	if os.IsNotExist(err) {
		return doctorCheck{ID: "config.client", Status: "warn", Summary: "客户端配置不存在：" + cfgPath}
	}
	return doctorCheck{ID: "config.client", Status: "fail", Summary: "客户端配置无法读取或解析：" + cfgPath, Detail: err.Error()}
}

// checkDoctorOpsConfig 检查管理员客户端配置是否可读且可解析。
func checkDoctorOpsConfig(opsCfgPath string) doctorCheck {
	err := opsapp.CheckConfig(opsCfgPath)
	if err == nil {
		return doctorCheck{ID: "config.ops", Status: "pass", Summary: "管理员配置可读取：" + opsCfgPath}
	}
	if os.IsNotExist(err) {
		return doctorCheck{ID: "config.ops", Status: "warn", Summary: "管理员配置不存在：" + opsCfgPath}
	}
	return doctorCheck{ID: "config.ops", Status: "fail", Summary: "管理员配置无法读取或解析：" + opsCfgPath, Detail: err.Error()}
}

// checkDoctorRemoteHealth 探测已配置的非回环远端执行面与 Ops 地址。
func checkDoctorRemoteHealth(ctx context.Context, cfgPath, opsCfgPath string) doctorCheck {
	gatewayURL, opsURL := doctorResolvedRemoteURLs(cfgPath, opsCfgPath)
	if gatewayURL == "" && opsURL == "" {
		return doctorCheck{ID: "health.remote", Status: "skip", Summary: "未配置远端 server，跳过 /healthz"}
	}
	var fails, oks []string
	if gatewayURL != "" {
		c := probeDoctorHealth(ctx, "health.remote", gatewayURL)
		if c.Status == "fail" {
			fails = append(fails, c.Summary)
		} else {
			oks = append(oks, gatewayURL+" /healthz")
		}
	}
	if opsURL != "" && opsURL != gatewayURL {
		c := probeDoctorOps(ctx, opsURL)
		if c.Status == "fail" {
			fails = append(fails, c.Summary)
		} else {
			oks = append(oks, opsURL+" ops")
		}
	}
	if len(fails) > 0 {
		return doctorCheck{ID: "health.remote", Status: "fail", Summary: strings.Join(fails, "；")}
	}
	if len(oks) == 0 {
		return doctorCheck{ID: "health.remote", Status: "skip", Summary: "未配置远端 server，跳过 /healthz"}
	}
	return doctorCheck{ID: "health.remote", Status: "pass", Summary: "已配置远端可达（" + strings.Join(oks, ", ") + "）"}
}

// doctorResolvedRemoteURLs 解析并过滤出非回环的远端网关与 Ops 地址。
func doctorResolvedRemoteURLs(cfgPath, opsCfgPath string) (gatewayURL, opsURL string) {
	gatewayURL = clientapp.ResolveConfiguredURL(cfgPath)
	opsURL = opsapp.ResolveConfiguredURL(opsCfgPath)
	if doctorLoopbackURL(gatewayURL) {
		gatewayURL = ""
	}
	if doctorLoopbackURL(opsURL) {
		opsURL = ""
	}
	return gatewayURL, opsURL
}

// probeDoctorOps 探测远端 /v1/ops/status 可达性。
func probeDoctorOps(ctx context.Context, base string) doctorCheck {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+"/v1/ops/status", nil)
	if err != nil {
		return doctorCheck{ID: "health.remote", Status: "fail", Summary: "无法构造 ops 探测请求：" + base, Detail: err.Error()}
	}
	resp, err := doctorHTTPClient.Do(req)
	if err != nil {
		return doctorCheck{ID: "health.remote", Status: "fail", Summary: base + " ops 不可达", Detail: err.Error()}
	}
	defer func() { _ = resp.Body.Close() }()
	return doctorCheck{ID: "health.remote", Status: "pass", Summary: base + " ops 可达"}
}

// probeDoctorHealth 探测目标地址的 /healthz 接口。
func probeDoctorHealth(ctx context.Context, id, base string) doctorCheck {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+"/healthz", nil)
	if err != nil {
		return doctorCheck{ID: id, Status: "fail", Summary: "无法构造 /healthz 请求：" + base, Detail: err.Error()}
	}
	resp, err := doctorHTTPClient.Do(req)
	if err != nil {
		return doctorCheck{ID: id, Status: "fail", Summary: base + " /healthz 不可达", Detail: err.Error()}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return doctorCheck{ID: id, Status: "fail", Summary: fmt.Sprintf("%s /healthz 返回 HTTP %d", base, resp.StatusCode)}
	}
	return doctorCheck{ID: id, Status: "pass", Summary: base + " /healthz 可达"}
}

// checkDoctorPATH 校验 PATH 中的 hbots 是否指向当前运行的可执行文件。
func checkDoctorPATH() doctorCheck {
	self, err := doctorExecutable()
	if err != nil {
		return doctorCheck{ID: "path.hbots", Status: "warn", Summary: "无法定位当前 hbots 二进制", Detail: err.Error()}
	}
	if resolved, e := filepath.EvalSymlinks(self); e == nil {
		self = resolved
	}
	found, err := doctorLookPath("hbots")
	if err != nil {
		return doctorCheck{ID: "path.hbots", Status: "warn", Summary: "PATH 中未找到 hbots", Hint: "将安装目录加入 PATH 后重开终端；macOS/Linux 默认 ~/.local/bin"}
	}
	if resolved, e := filepath.EvalSymlinks(found); e == nil {
		found = resolved
	}
	if filepath.Clean(found) != filepath.Clean(self) {
		return doctorCheck{ID: "path.hbots", Status: "warn", Summary: "PATH 中的 hbots 与当前二进制不一致", Detail: "PATH=" + found + " current=" + self, Hint: "确认 which hbots 指向当前安装；避免混用旧副本"}
	}
	return doctorCheck{ID: "path.hbots", Status: "pass", Summary: "PATH 中的 hbots 与当前二进制一致"}
}

// doctorLoopbackAddr 报告主机地址是否为本机回环地址。
func doctorLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		return false
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return host == "localhost" || (ip != nil && ip.IsLoopback())
}

// doctorDaemonRestartHint 生成与当前启动方式匹配的守护进程重启提示命令。
func doctorDaemonRestartHint(st clientapp.DaemonServiceStatus, opts doctorOpts, sock, state string) string {
	if strings.TrimSpace(opts.socket) != "" || strings.TrimSpace(opts.state) != "" {
		return fmt.Sprintf("hbots client daemon stop --socket %s && hbots client daemon start --socket %s --state-file %s", sock, sock, state)
	}
	if owned, err := updateDaemonSupervisor(st.PID); err == nil && owned {
		switch runtime.GOOS {
		case "linux":
			return "systemctl --user restart " + clientapp.DaemonSystemdUnitName
		case "darwin":
			return "launchctl kickstart -k gui/$(id -u)/" + clientapp.DaemonLaunchAgentLabel
		}
	}
	return "hbots client daemon stop && hbots client daemon start"
}

// doctorLoopbackURL 报告 URL 主机是否为本机回环地址。
func doctorLoopbackURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	return doctorLoopbackAddr(u.Host)
}

// printDoctor 以可读文本格式打印全部诊断结果与汇总计数。
func printDoctor(out io.Writer, report doctorReport) error {
	for _, c := range report.Checks {
		if _, err := fmt.Fprintf(out, "[%s] %s\n", strings.ToUpper(c.Status), c.Summary); err != nil {
			return err
		}
		if c.Detail != "" {
			if _, err := fmt.Fprintf(out, "  %s\n", c.Detail); err != nil {
				return err
			}
		}
		if c.Hint != "" {
			if _, err := fmt.Fprintf(out, "  建议：%s\n", c.Hint); err != nil {
				return err
			}
		}
	}
	_, err := fmt.Fprintf(out, "汇总：pass=%d warn=%d fail=%d skip=%d\n", report.Pass, report.Warn, report.Fail, report.Skip)
	return err
}
