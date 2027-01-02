//go:build linux

package main

import (
	"fmt"
	"os"
	"strings"
)

// readProcessArgs 在 Linux 上读取 /proc/<pid>/cmdline 获取目标进程命令行参数。
func readProcessArgs(pid int) ([]string, error) {
	if pid <= 0 {
		return nil, fmt.Errorf("无效进程 ID")
	}
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return nil, err
	}
	raw := strings.TrimRight(string(data), "\x00")
	if raw == "" {
		return nil, fmt.Errorf("进程 %d 命令行为空", pid)
	}
	return strings.Split(raw, "\x00"), nil
}

// readProcessEnv 在 Linux 上读取 /proc/<pid>/environ 获取目标进程环境变量。
func readProcessEnv(pid int) (map[string]string, error) {
	if pid <= 0 {
		return nil, fmt.Errorf("无效进程 ID")
	}
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	if err != nil {
		return nil, err
	}
	return parseProcEnv(data), nil
}

// parseProcEnv 将以 NUL 分隔的 /proc/<pid>/environ 字节流解析为键值对映射。
func parseProcEnv(data []byte) map[string]string {
	out := map[string]string{}
	for _, item := range strings.Split(strings.TrimRight(string(data), "\x00"), "\x00") {
		if k, v, ok := strings.Cut(item, "="); ok && k != "" {
			out[k] = v
		}
	}
	return out
}
