package daemon

import (
	"bytes"
	"cmp"
	"context"
	"encoding/xml"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// 用户级开机自启配置的名称与标签常量。
const (
	LaunchAgentLabel = "com.hbots.client.daemon"
	SystemdUnitName  = "hbots-client-daemon.service"
	WindowsTaskName  = "HBotsClientDaemon"
)

// AutostartSpec 定义生成用户级开机自启配置所需的参数。
type AutostartSpec struct {
	GOOS       string
	HomeDir    string
	Executable string
	ConfigPath string
	SocketPath string
	StatePath  string
	Pipeline   string
	To         string
	Interval   time.Duration
}

// AutostartResult 描述已生成或已安装的用户级开机自启配置信息。
type AutostartResult struct {
	OS         string `json:"os"`
	Kind       string `json:"kind"`
	Path       string `json:"path"`
	Command    string `json:"command"`
	Registered bool   `json:"registered,omitempty"`
	Content    string `json:"-"`
}

// CommandRunner 抽象外部系统命令执行函数，便于测试替换。
type CommandRunner func(ctx context.Context, name string, args ...string) error

// RenderAutostart 根据目标操作系统生成 launchd、systemd --user 或 Windows 计划任务配置。
func RenderAutostart(spec AutostartSpec) (AutostartResult, error) {
	goos := cmp.Or(strings.TrimSpace(spec.GOOS), runtime.GOOS)
	home := strings.TrimSpace(spec.HomeDir)
	if home == "" {
		var err error
		if home, err = os.UserHomeDir(); err != nil {
			return AutostartResult{}, err
		}
	}
	exe, err := resolveExecutablePath(spec.Executable, goos)
	if err != nil {
		return AutostartResult{}, err
	}
	switch goos {
	case "darwin":
		args := autostartArgs(spec, true)
		path := filepath.Join(home, "Library", "LaunchAgents", LaunchAgentLabel+".plist")
		logPath := filepath.Join(home, ".hbots", "daemon.log")
		var b strings.Builder
		b.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n<plist version=\"1.0\">\n<dict>\n")
		fmt.Fprintf(&b, "  <key>Label</key>\n  <string>%s</string>\n", xmlEscape(LaunchAgentLabel))
		b.WriteString("  <key>ProgramArguments</key>\n  <array>\n")
		for _, a := range append([]string{exe}, args...) {
			fmt.Fprintf(&b, "    <string>%s</string>\n", xmlEscape(a))
		}
		b.WriteString("  </array>\n  <key>RunAtLoad</key>\n  <true/>\n  <key>KeepAlive</key>\n  <dict>\n    <key>SuccessfulExit</key>\n    <false/>\n  </dict>\n  <key>LimitLoadToSessionType</key>\n  <string>Aqua</string>\n")
		fmt.Fprintf(&b, "  <key>StandardOutPath</key>\n  <string>%s</string>\n  <key>StandardErrorPath</key>\n  <string>%s</string>\n", xmlEscape(logPath), xmlEscape(logPath))
		b.WriteString("</dict>\n</plist>\n")
		return AutostartResult{OS: "darwin", Kind: "launchd", Path: path, Command: "launchctl load -w " + path, Content: b.String()}, nil
	case "linux":
		args := autostartArgs(spec, true)
		path := filepath.Join(home, ".config", "systemd", "user", SystemdUnitName)
		quoted := make([]string, 0, len(args)+1)
		for _, a := range append([]string{exe}, args...) {
			quoted = append(quoted, quoteSystemd(a))
		}
		content := fmt.Sprintf("[Unit]\nDescription=HBots Client Notification Daemon\nAfter=graphical-session.target\n\n[Service]\nType=simple\nExecStart=%s\nRestart=on-failure\nRestartSec=5\n\n[Install]\nWantedBy=default.target\n", strings.Join(quoted, " "))
		return AutostartResult{OS: "linux", Kind: "systemd-user", Path: path, Command: "systemctl --user daemon-reload && systemctl --user enable --now " + SystemdUnitName, Content: content}, nil
	case "windows":
		// Windows 下省略 --foreground，由 detach_windows.go（CREATE_NO_WINDOW）拉起隐藏后台进程并立即退出，避免残留控制台窗口。
		args := autostartArgs(spec, false)
		path := filepath.Join(home, ".hbots", "hbots-client-daemon-task.xml")
		quoted := make([]string, 0, len(args))
		for _, a := range args {
			quoted = append(quoted, quoteWindowsArg(a))
		}
		// 必须以 InteractiveToken（当前用户登录会话）运行，不能使用 Session 0 服务，以确保 Toast 弹窗正常显示。
		content := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <Triggers>
    <LogonTrigger><Enabled>true</Enabled></LogonTrigger>
  </Triggers>
  <Principals>
    <Principal id="Author">
      <LogonType>InteractiveToken</LogonType>
      <RunLevel>LeastPrivilege</RunLevel>
    </Principal>
  </Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <Hidden>true</Hidden>
    <Enabled>true</Enabled>
  </Settings>
  <Actions Context="Author">
    <Exec>
      <Command>%s</Command>
      <Arguments>%s</Arguments>
    </Exec>
  </Actions>
</Task>
`, xmlEscape(exe), xmlEscape(strings.Join(quoted, " ")))
		return AutostartResult{OS: "windows", Kind: "windows-scheduled-task", Path: path, Command: fmt.Sprintf(`schtasks /Create /TN %s /XML "%s" /F`, WindowsTaskName, path), Content: content}, nil
	default:
		return AutostartResult{}, fmt.Errorf("不支持的操作系统自启配置：%s", goos)
	}
}

// InstallAutostart 写入用户级开机自启配置，在 Windows 上同时注册登录计划任务。
func InstallAutostart(ctx context.Context, spec AutostartSpec, run CommandRunner) (AutostartResult, error) {
	res, err := RenderAutostart(spec)
	if err != nil {
		return AutostartResult{}, err
	}
	if err := writeFileAtomic0600(res.Path, []byte(res.Content)); err != nil {
		return AutostartResult{}, fmt.Errorf("写入开机自启配置失败: %w", err)
	}
	if res.OS == "windows" {
		if run == nil {
			run = defaultCommandRunner
		}
		if err := run(ctx, "schtasks", "/Create", "/TN", WindowsTaskName, "/XML", res.Path, "/F"); err != nil {
			return res, fmt.Errorf("注册 Windows 登录计划任务失败: %w", err)
		}
		res.Registered = true
	}
	return res, nil
}

// defaultCommandRunner 使用 os/exec 执行外部命令并返回合并输出错误。
func defaultCommandRunner(ctx context.Context, name string, args ...string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s: %w (%s)", name, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// resolveExecutablePath 解析并归一化守护进程可执行文件路径。
func resolveExecutablePath(exe, goos string) (string, error) {
	exe = strings.TrimSpace(exe)
	if exe == "" {
		var err error
		if exe, err = executablePath(); err != nil {
			return "", err
		}
		exe = strings.TrimSpace(exe)
	}
	if exe == "" {
		return "", fmt.Errorf("无法解析可执行文件路径")
	}
	if goos == "windows" && runtime.GOOS != "windows" && isWindowsAbsPath(exe) {
		return exe, nil
	}
	abs, err := filepath.Abs(exe)
	if err != nil {
		return "", fmt.Errorf("解析可执行文件绝对路径失败: %w", err)
	}
	return filepath.Clean(abs), nil
}

// isWindowsAbsPath 报告路径是否符合 Windows 盘符或 UNC 绝对路径格式。
func isWindowsAbsPath(p string) bool {
	if strings.HasPrefix(p, `\\`) {
		return true
	}
	return len(p) >= 3 && ((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z')) && p[1] == ':' && (p[2] == '\\' || p[2] == '/')
}

// autostartArgs 组装开机自启条目调用 hbots client daemon start 的参数列表。
func autostartArgs(spec AutostartSpec, foreground bool) []string {
	args := []string{"client", "daemon", "start"}
	if foreground {
		args = append(args, "--foreground")
	}
	if p := strings.TrimSpace(spec.ConfigPath); p != "" {
		args = append(args, "--config", p)
	}
	if p := strings.TrimSpace(spec.SocketPath); p != "" {
		args = append(args, "--socket", p)
	}
	if p := strings.TrimSpace(spec.StatePath); p != "" {
		args = append(args, "--state-file", p)
	}
	if spec.Interval > 0 && spec.Interval != DefaultInterval {
		args = append(args, "--interval", spec.Interval.String())
	}
	if p := strings.TrimSpace(spec.Pipeline); p != "" && p != DefaultPipeline {
		args = append(args, "--pipeline", p)
	}
	if to := strings.TrimSpace(spec.To); to != "" {
		args = append(args, "--to", to)
	}
	return args
}

// xmlEscape 对字符串执行 XML 实体转义。
func xmlEscape(s string) string {
	var buf bytes.Buffer
	_ = xml.EscapeText(&buf, []byte(s))
	return buf.String()
}

// quoteSystemd 对 systemd ExecStart 参数执行必要的反斜杠、引号与百分号转义。
func quoteSystemd(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	s = strings.ReplaceAll(s, `%`, `%%`)
	if strings.ContainsAny(s, " \t\n\"'") {
		return `"` + s + `"`
	}
	return s
}

// quoteWindowsArg 在包含空白或双引号时为 Windows 命令行参数加引号。
func quoteWindowsArg(s string) string {
	if s == "" || strings.ContainsAny(s, " \t\"") {
		return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"`
	}
	return s
}
