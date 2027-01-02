package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	clientapp "github.com/SongZihuan/hbots/hbots/internal/client/app"
	"github.com/SongZihuan/hbots/hbots/internal/server/app"
)

// 供自更新后进程探测与重启测试覆写的包级接缝变量与哨兵错误。
var (
	errRestartSkipped        = errors.New("restart skipped")
	updateReadProcessArgs    = readProcessArgs
	updateReadProcessEnv     = readProcessEnv
	updateServerServiceState = localServerServiceState
	updateDaemonSupervisor   = localDaemonSupervisor
	updateRestartSupervisor  = restartSupervisedDaemon
	updateServerServiceCmd   = app.ControlService
	updateServerServiceMatch = serverProcessMatchesService
	updateServerProbe        = app.Probe
	updateDaemonProbe        = clientapp.ProbeDaemon
)

// handleUpdatedProcesses 探测运行中的旧进程并按 --restart 决定重启或输出指引。
func handleUpdatedProcesses(ctx context.Context, out io.Writer, restart bool) error {
	home, sock, state, pathErr := resolveUpdateProbePaths()
	if pathErr != nil {
		_, _ = fmt.Fprintf(out, "警告：解析探测路径失败：%v\n", pathErr)
	} else if _, err := fmt.Fprintf(out, "探测范围：server home=%s；daemon socket=%s state=%s\n", home, sock, state); err != nil {
		return err
	}
	serverOn, serverErr := updateProbeServer()
	daemonOn, daemonErr := updateProbeDaemon()
	if serverErr != nil {
		if _, err := fmt.Fprintf(out, "警告：探测 hbots server 失败（未视为未运行）：%v\n", serverErr); err != nil {
			return err
		}
	}
	if daemonErr != nil {
		if _, err := fmt.Fprintf(out, "警告：探测 hbots client daemon 失败（未视为未运行）：%v\n", daemonErr); err != nil {
			return err
		}
	}
	serverHint := serverOn || serverErr != nil
	daemonHint := daemonOn || daemonErr != nil
	if !serverHint && !daemonHint {
		return nil
	}
	if restart {
		if serverErr != nil {
			if _, err := fmt.Fprintln(out, "已跳过 hbots server 自动重启：状态探测失败，请在确认进程后手动重启。"); err != nil {
				return err
			}
		} else if serverOn {
			if err := applyRestart(out, "hbots server", updateRestartServer(ctx)); err != nil {
				return err
			}
		}
		if daemonErr != nil {
			if _, err := fmt.Fprintln(out, "已跳过 hbots client daemon 自动重启：状态探测失败，请在确认进程后手动重启。"); err != nil {
				return err
			}
		} else if daemonOn {
			if err := applyRestart(out, "hbots client daemon", updateRestartDaemon(ctx)); err != nil {
				return err
			}
		}
		return nil
	}
	if _, err := fmt.Fprintln(out, "后台仍在运行旧进程，请执行："); err != nil {
		return err
	}
	if serverHint {
		if _, err := fmt.Fprintln(out, "  "+serverRestartHint()); err != nil {
			return err
		}
	}
	if daemonHint {
		if _, err := fmt.Fprintln(out, "  "+daemonRestartHint()); err != nil {
			return err
		}
	}
	return nil
}

// applyRestart 统一格式化单个后台进程的重启成功、跳过或失败结果。
func applyRestart(out io.Writer, name string, err error) error {
	if err == nil {
		_, printErr := fmt.Fprintf(out, "已重启 %s\n", name)
		return printErr
	}
	if errors.Is(err, errRestartSkipped) {
		_, printErr := fmt.Fprintf(out, "已跳过 %s 自动重启：%v\n", name, err)
		return printErr
	}
	return fmt.Errorf("重启 %s 失败：%w", name, err)
}

// resolveUpdateProbePaths 解析探测 server 与 daemon 所需的默认或覆写路径。
func resolveUpdateProbePaths() (home, sock, state string, err error) {
	home, err = app.ResolveHome(updateServerHome)
	if err != nil {
		return "", "", "", err
	}
	sock, state, err = clientapp.ResolveDaemonPaths(updateDaemonSocket, updateDaemonState)
	if err != nil {
		return "", "", "", err
	}
	return home, sock, state, nil
}

// probeLocalServer 探测本机 hbots server 是否处于运行或启动态。
func probeLocalServer() (bool, error) {
	home, _, _, err := resolveUpdateProbePaths()
	if err != nil {
		return false, err
	}
	st, err := updateServerProbe(context.Background(), home)
	if err != nil {
		return false, err
	}
	return st.State == "running" || st.State == "starting", nil
}

// probeLocalDaemon 探测本机 hbots client daemon 是否处于运行态。
func probeLocalDaemon() (bool, error) {
	_, sock, state, err := resolveUpdateProbePaths()
	if err != nil {
		return false, err
	}
	st, err := updateDaemonProbe(context.Background(), sock, state, "")
	if err != nil {
		return false, err
	}
	return st.State == "running", nil
}

// serverRestartHint 返回与当前托管模式匹配的 server 重启建议命令。
func serverRestartHint() string {
	home, _, _, err := resolveUpdateProbePaths()
	if err == nil {
		if st, serr := updateServerServiceState(home); serr == nil && st == "running" && strings.TrimSpace(updateServerHome) == "" {
			return "hbots server service stop && hbots server service start"
		}
	}
	if home != "" && strings.TrimSpace(updateServerHome) != "" {
		return "停止当前 hbots server 进程后重新执行：hbots server start --home " + home
	}
	return "停止当前 hbots server 进程后重新执行：hbots server start"
}

// daemonRestartHint 返回与当前托管模式匹配的 daemon 重启建议命令。
func daemonRestartHint() string {
	if owned, err := updateDaemonSupervisor(0); err == nil && owned {
		switch runtime.GOOS {
		case "linux":
			return "systemctl --user restart " + clientapp.DaemonSystemdUnitName
		case "darwin":
			return "launchctl kickstart -k gui/$(id -u)/" + clientapp.DaemonLaunchAgentLabel
		}
	}
	_, sock, state, err := resolveUpdateProbePaths()
	cmd := "hbots client daemon stop && hbots client daemon start"
	if err == nil && (strings.TrimSpace(updateDaemonSocket) != "" || strings.TrimSpace(updateDaemonState) != "") {
		cmd = fmt.Sprintf("hbots client daemon stop --socket %s && hbots client daemon start --socket %s --state-file %s", sock, sock, state)
	}
	return cmd
}

// restartLocalServer 在确认由用户级系统服务监管时重启 hbots server，否则跳过并提示。
func restartLocalServer(ctx context.Context) error {
	home, _, _, err := resolveUpdateProbePaths()
	if err != nil {
		return err
	}
	st, err := updateServerProbe(ctx, home)
	if err != nil {
		return err
	}
	svc, serr := updateServerServiceState(home)
	if serr != nil && !serviceQueryMeansUnmanaged(serr) {
		return fmt.Errorf("%w: 无法确认 hbots server 是否由系统服务监管，已避免停掉后拉成孤立进程。请手动执行：hbots server service stop && hbots server service start。原因：%v", errRestartSkipped, serr)
	}
	_, err = updateReadProcessArgs(st.PID)
	_ = err
	if serr == nil && svc == "running" {
		matched, matchErr := updateServerServiceMatch(st)
		if matchErr != nil {
			return fmt.Errorf("%w: 无法确认探测到的 server 是否就是系统服务进程，已避免重启错误目标。请手动执行：hbots server service status。原因：%v", errRestartSkipped, matchErr)
		}
		if matched {
			if _, err := updateServerServiceCmd(home, "", "stop"); err != nil {
				return err
			}
			_, err = updateServerServiceCmd(home, "", "start")
			return err
		}
	}
	return fmt.Errorf("%w: 当前 hbots server 非用户级系统服务托管，请停止原进程后重新执行 hbots server start", errRestartSkipped)
}

// restartLocalDaemon 在确认无凭据泄漏与托管冲突的前提下重启运行中的通知守护进程。
func restartLocalDaemon(ctx context.Context) error {
	_, sock, state, err := resolveUpdateProbePaths()
	if err != nil {
		return err
	}
	st, err := updateDaemonProbe(ctx, sock, state, "")
	if err != nil {
		return err
	}
	owned, superErr := updateDaemonSupervisor(st.PID)
	if superErr != nil {
		return fmt.Errorf("%w: 无法确认 daemon 是否由 launchd/systemd 监管，已避免停掉后拉成孤立进程。请按原监管方式手动重启。原因：%v", errRestartSkipped, superErr)
	}
	if owned {
		return updateRestartSupervisor(ctx)
	}
	args, err := updateReadProcessArgs(st.PID)
	if err != nil {
		return fmt.Errorf("%w: 无法读取运行中 daemon 的启动参数，已避免用默认参数覆盖重启。请按原参数手动执行：%s。原因：%v", errRestartSkipped, daemonRestartHint(), err)
	}
	if processFlag(args, "--token") != "" || hasProcessFlag(args, "--token") {
		return fmt.Errorf("%w: 原 daemon 通过 --token 启动，无法在不回显凭据的前提下无损还原。请按原参数手动重启", errRestartSkipped)
	}
	env, envErr := updateReadProcessEnv(st.PID)
	if envErr != nil {
		return fmt.Errorf("%w: 无法读取运行中 daemon 的环境变量，不能确认是否通过 HBOTS_TOKEN 启动。请按原参数手动重启。原因：%v", errRestartSkipped, envErr)
	}
	origToken := strings.TrimSpace(envValueFold(env, "HBOTS_TOKEN"))
	updaterToken := strings.TrimSpace(os.Getenv("HBOTS_TOKEN"))
	if origToken != "" || updaterToken != "" {
		return fmt.Errorf("%w: 原 daemon 或当前 update 进程环境中带有 Token，无法在不改变凭据的前提下自动重启。请按原参数手动重启", errRestartSkipped)
	}
	opts := clientapp.DaemonSpawnOptions{SocketPath: sock, StatePath: state, ConfigPath: processFlag(args, "--config")}
	if opts.ConfigPath == "" {
		opts.ConfigPath = processFlag(args, "-c")
	}
	if v := processFlag(args, "--socket"); v != "" {
		opts.SocketPath = v
	}
	if v := processFlag(args, "--state-file"); v != "" {
		opts.StatePath = v
	}
	if v := processFlag(args, "--url"); v != "" {
		opts.ServerURL = v
	}
	if v := processFlag(args, "--pipeline"); v != "" {
		opts.Pipeline = v
	}
	if v := processFlag(args, "--to"); v != "" {
		opts.To = v
	}
	if v := processFlag(args, "--interval"); v != "" {
		d, perr := time.ParseDuration(v)
		if perr != nil {
			return fmt.Errorf("%w: 无法解析原 daemon --interval %q", errRestartSkipped, v)
		}
		opts.Interval = d
	} else if st.Interval != "" {
		if d, perr := time.ParseDuration(st.Interval); perr == nil {
			opts.Interval = d
		}
	}
	if v := processFlag(args, "--timeout"); v != "" {
		d, perr := time.ParseDuration(v)
		if perr != nil {
			return fmt.Errorf("%w: 无法解析原 daemon --timeout %q", errRestartSkipped, v)
		}
		opts.Timeout = d
	}
	_, err = clientapp.RestartDaemon(ctx, opts)
	return err
}

// localServerServiceState 查询用户级 hbots server 系统服务状态。
func localServerServiceState(home string) (string, error) {
	return app.ControlService(home, "", "status")
}

// serviceQueryMeansUnmanaged 判定服务状态查询错误是否表示未安装系统服务。
func serviceQueryMeansUnmanaged(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "not installed") || strings.Contains(msg, "does not exist") || strings.Contains(msg, "not found") || strings.Contains(msg, "could not find")
}

// serverProcessMatchesService 核对探测到的 server 进程 PID 是否与系统服务主 PID 一致。
func serverProcessMatchesService(st app.Status) (bool, error) {
	pid, err := localServerServicePID()
	if err != nil {
		return false, err
	}
	return pid > 0 && st.PID == pid, nil
}

// localDaemonSupervisor 检查指定 PID 是否由 launchd 或 systemd --user 监管。
func localDaemonSupervisor(pid int) (bool, error) {
	switch runtime.GOOS {
	case "linux":
		out, err := exec.Command("systemctl", "--user", "show", "-p", "MainPID", "-p", "ActiveState", "-p", "LoadState", clientapp.DaemonSystemdUnitName).Output()
		if err != nil {
			return false, err
		}
		text := string(out)
		if strings.Contains(text, "LoadState=not-found") || !strings.Contains(text, "ActiveState=active") {
			return false, nil
		}
		mainPID := 0
		for _, line := range strings.Split(text, "\n") {
			if strings.HasPrefix(line, "MainPID=") {
				mainPID, _ = strconv.Atoi(strings.TrimPrefix(line, "MainPID="))
			}
		}
		if pid > 0 && mainPID > 0 && pid != mainPID {
			return false, nil
		}
		return mainPID > 0, nil
	case "darwin":
		out, err := exec.Command("launchctl", "print", "gui/"+strconv.Itoa(os.Getuid())+"/"+clientapp.DaemonLaunchAgentLabel).Output()
		if err != nil {
			if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() != 0 {
				msg := strings.ToLower(string(ee.Stderr) + err.Error())
				if strings.Contains(msg, "could not find") || strings.Contains(msg, "no such") {
					return false, nil
				}
			}
			return false, err
		}
		if pid <= 0 {
			return true, nil
		}
		return launchdOutputHasPID(string(out), pid), nil
	default:
		return false, nil
	}
}

// restartSupervisedDaemon 通过平台服务管理器重启受监管的通知守护进程。
func restartSupervisedDaemon(ctx context.Context) error {
	switch runtime.GOOS {
	case "linux":
		return exec.CommandContext(ctx, "systemctl", "--user", "restart", clientapp.DaemonSystemdUnitName).Run()
	case "darwin":
		return exec.CommandContext(ctx, "launchctl", "kickstart", "-k", "gui/"+strconv.Itoa(os.Getuid())+"/"+clientapp.DaemonLaunchAgentLabel).Run()
	default:
		return fmt.Errorf("%w: 当前平台的 daemon 监管进程无法自动重启，请按原监管方式手动重启", errRestartSkipped)
	}
}

// localServerServicePID 读取平台服务管理器报告的 hbots-server 主进程 PID。
func localServerServicePID() (int, error) {
	switch runtime.GOOS {
	case "linux":
		out, err := exec.Command("systemctl", "--user", "show", "-p", "MainPID", "-p", "ActiveState", "hbots-server.service").Output()
		if err != nil {
			return 0, err
		}
		if !strings.Contains(string(out), "ActiveState=active") {
			return 0, nil
		}
		for _, line := range strings.Split(string(out), "\n") {
			if strings.HasPrefix(line, "MainPID=") {
				pid, _ := strconv.Atoi(strings.TrimPrefix(line, "MainPID="))
				return pid, nil
			}
		}
		return 0, nil
	case "darwin":
		out, err := exec.Command("launchctl", "print", "gui/"+strconv.Itoa(os.Getuid())+"/hbots-server").Output()
		if err != nil {
			return 0, err
		}
		return parseLaunchdPID(string(out)), nil
	case "windows":
		out, err := exec.Command("sc", "queryex", "hbots-server").Output()
		if err != nil {
			return 0, err
		}
		for _, line := range strings.Split(string(out), "\n") {
			fields := strings.Fields(strings.TrimSpace(line))
			if len(fields) >= 3 && strings.EqualFold(fields[0], "PID") {
				pid, _ := strconv.Atoi(fields[len(fields)-1])
				return pid, nil
			}
		}
		return 0, nil
	default:
		return 0, fmt.Errorf("当前平台无法读取 hbots-server 服务进程 ID")
	}
}

// envValueFold 忽略键名大小写从环境变量映射中取值。
func envValueFold(env map[string]string, key string) string {
	if v, ok := env[key]; ok {
		return v
	}
	for k, v := range env {
		if strings.EqualFold(k, key) {
			return v
		}
	}
	return ""
}

// launchdOutputHasPID 报告 launchctl 输出中的主 PID 是否等于指定 pid。
func launchdOutputHasPID(out string, pid int) bool {
	return parseLaunchdPID(out) == pid && pid > 0
}

// parseLaunchdPID 从 launchctl print 输出文本中提取主进程 PID。
func parseLaunchdPID(out string) int {
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "pid = ") {
			pid, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, "pid = ")))
			if err == nil {
				return pid
			}
		}
	}
	return 0
}

// processFlag 从进程命令行参数切片中提取指定标志的参数值。
func processFlag(args []string, name string) string {
	for i := 0; i < len(args); i++ {
		if args[i] == name && i+1 < len(args) {
			return args[i+1]
		}
		if strings.HasPrefix(args[i], name+"=") {
			return strings.TrimPrefix(args[i], name+"=")
		}
	}
	return ""
}

// hasProcessFlag 报告进程命令行参数切片中是否包含指定标志。
func hasProcessFlag(args []string, name string) bool {
	for _, arg := range args {
		if arg == name || strings.HasPrefix(arg, name+"=") {
			return true
		}
	}
	return false
}
