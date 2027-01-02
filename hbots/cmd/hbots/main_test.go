package main_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	clientapp "github.com/SongZihuan/hbots/hbots/internal/client/app"
)

// Stable CLI exit codes from the public client application contract.
const (
	ExitOK           = clientapp.ExitOK
	ExitError        = clientapp.ExitError
	ExitUsage        = clientapp.ExitUsage
	ExitAuth         = clientapp.ExitAuth
	ExitUnreachable  = clientapp.ExitUnreachable
	ExitServerFailed = clientapp.ExitServerFailed
)

var hbotsTestBinary string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "hbots-cli-test-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "create CLI test directory: %v\n", err)
		os.Exit(1)
	}
	name := "hbots"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	hbotsTestBinary = filepath.Join(dir, name)
	build := exec.Command("go", "build", "-o", hbotsTestBinary, ".")
	if out, buildErr := build.CombinedOutput(); buildErr != nil {
		fmt.Fprintf(os.Stderr, "build hbots: %v\n%s", buildErr, out)
		_ = os.RemoveAll(dir)
		os.Exit(1)
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

type cliResult struct {
	Code   int
	Stdout string
	Stderr string
}

func runCLI(t *testing.T, stdin string, args ...string) cliResult {
	t.Helper()
	cmd := exec.Command(hbotsTestBinary, args...)
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	result := cliResult{Stdout: stdout.String(), Stderr: stderr.String()}
	if err == nil {
		return result
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("run hbots %v: %v", args, err)
	}
	result.Code = exitErr.ExitCode()
	return result
}

type cliExitError struct {
	code    int
	message string
}

func (e *cliExitError) Error() string { return e.message }
func (e *cliExitError) ExitCode() int { return e.code }

func execute(t *testing.T, args ...string) (string, error) {
	t.Helper()
	return executeIn(t, "", args...)
}

func executeIn(t *testing.T, stdin string, args ...string) (string, error) {
	t.Helper()
	result := runCLI(t, stdin, args...)
	if result.Code == ExitOK {
		return result.Stdout, nil
	}
	message := strings.TrimSpace(result.Stderr)
	message = strings.TrimPrefix(message, "error: ")
	if message == "" {
		var envelope jsonEnvelopeResp
		if json.Unmarshal([]byte(strings.TrimSpace(result.Stdout)), &envelope) == nil && envelope.Error != nil {
			message = envelope.Error.Message
		}
	}
	if message == "" {
		message = fmt.Sprintf("hbots exited with status %d", result.Code)
	}
	return result.Stdout, &cliExitError{code: result.Code, message: message}
}

func parseAvailableCommands(out string) []string {
	var cmds []string
	inSection := false
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) == "Available Commands:" {
			inSection = true
			continue
		}
		if !inSection {
			continue
		}
		if strings.TrimSpace(line) == "" {
			break
		}
		if fields := strings.Fields(line); len(fields) > 0 {
			cmds = append(cmds, fields[0])
		}
	}
	return cmds
}

func TestHelp(t *testing.T) {
	out, err := execute(t, "--help")
	if err != nil {
		t.Fatalf("--help: %v", err)
	}
	for _, want := range []string{
		"HBots — 面向人与 AI 协同的命令行与审批工作台",
		"server", "管理 HBots 服务端与系统用户级服务",
		"ops", "远程运维与管理服务端",
		"client", "普通用户执行面客户端命令行",
		"version", "查看 hbots 版本",
		"update", "从 GitHub Releases 检查并升级 hbots 二进制",
		"doctor", "只读诊断本机 hbots 环境与进程",
		"help",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("--help output missing %q:\n%s", want, out)
		}
	}

	gotCmds := parseAvailableCommands(out)
	wantCmds := map[string]bool{
		"client":     true,
		"completion": true,
		"help":       true,
		"ops":        true,
		"server":     true,
		"doctor":     true,
		"update":     true,
		"version":    true,
	}
	gotSet := make(map[string]bool, len(gotCmds))
	for _, name := range gotCmds {
		gotSet[name] = true
		if !wantCmds[name] {
			t.Errorf("--help listed unexpected top-level command %q:\n%s", name, out)
		}
	}
	for name := range wantCmds {
		if !gotSet[name] {
			t.Errorf("--help missing expected top-level command %q (got %v):\n%s", name, gotCmds, out)
		}
	}
	for _, removed := range []string{"user", "secret", "pipeline", "validate", "tui", "daemon"} {
		if gotSet[removed] {
			t.Errorf("--help still exposes removed top-level command %q:\n%s", removed, out)
		}
	}
}

func TestVersionCommand(t *testing.T) {
	out, err := execute(t, "version")
	if err != nil {
		t.Fatalf("version: %v", err)
	}
	if got := strings.TrimSpace(out); got == "" {
		t.Fatal("version output is empty")
	}
}

func TestVersionFlag(t *testing.T) {
	versionOut, err := execute(t, "version")
	if err != nil {
		t.Fatalf("version: %v", err)
	}
	out, err := execute(t, "--version")
	if err != nil {
		t.Fatalf("--version: %v", err)
	}
	if want := strings.TrimSpace(versionOut); !strings.Contains(out, want) {
		t.Errorf("--version output missing %q:\n%s", want, out)
	}
}

func TestUnknownCommand(t *testing.T) {
	_, err := execute(t, "not-a-command")
	if err == nil {
		t.Fatal("expected error for unknown command")
	}
}

func TestRemovedLegacyTopLevelCommands(t *testing.T) {
	for _, name := range []string{"user", "secret", "pipeline", "validate", "tui", "daemon"} {
		if _, err := execute(t, name); err == nil {
			t.Errorf("expected removed top-level command %q to return an error", name)
		}
	}
}
