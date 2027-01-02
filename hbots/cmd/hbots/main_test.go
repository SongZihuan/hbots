package main

import (
	"bytes"
	"strings"
	"testing"
)

func execute(t *testing.T, args ...string) (string, error) {
	t.Helper()
	return executeIn(t, "", args...)
}

func executeIn(t *testing.T, stdin string, args ...string) (string, error) {
	t.Helper()
	cmd := newRootCmd()
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)
	if stdin != "" {
		cmd.SetIn(strings.NewReader(stdin))
	}
	cmd.SetArgs(args)
	err := cmd.Execute()
	return buf.String(), err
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
	if got := strings.TrimSpace(out); got != version {
		t.Errorf("version = %q, want %q", got, version)
	}
}

func TestVersionFlag(t *testing.T) {
	out, err := execute(t, "--version")
	if err != nil {
		t.Fatalf("--version: %v", err)
	}
	if !strings.Contains(out, version) {
		t.Errorf("--version output missing %q:\n%s", version, out)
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
