//go:build windows

package main

import (
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"unicode"
)

func readProcessArgs(pid int) ([]string, error) {
	if pid <= 0 {
		return nil, fmt.Errorf("无效进程 ID")
	}
	out, err := exec.Command("powershell", "-NoProfile", "-Command", "(Get-CimInstance Win32_Process -Filter 'ProcessId="+strconv.Itoa(pid)+"').CommandLine").Output()
	if err != nil {
		return nil, err
	}
	args := splitWindowsCmdline(strings.TrimSpace(string(out)))
	if len(args) == 0 {
		return nil, fmt.Errorf("进程 %d 命令行为空", pid)
	}
	return args, nil
}

func readProcessEnv(pid int) (map[string]string, error) {
	return nil, fmt.Errorf("当前平台无法读取进程 %d 的环境变量", pid)
}

func splitWindowsCmdline(s string) []string {
	var args []string
	var b strings.Builder
	inQuote := false
	for _, r := range s {
		switch {
		case r == '"':
			inQuote = !inQuote
		case unicode.IsSpace(r) && !inQuote:
			if b.Len() > 0 {
				args = append(args, b.String())
				b.Reset()
			}
		default:
			b.WriteRune(r)
		}
	}
	if b.Len() > 0 {
		args = append(args, b.String())
	}
	return args
}
