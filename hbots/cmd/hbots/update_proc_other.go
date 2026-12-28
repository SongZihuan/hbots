//go:build !linux && !darwin && !windows

package main

import "fmt"

func readProcessArgs(pid int) ([]string, error) {
	return nil, fmt.Errorf("当前平台无法读取进程 %d 的启动参数", pid)
}

func readProcessEnv(pid int) (map[string]string, error) {
	return nil, fmt.Errorf("当前平台无法读取进程 %d 的环境变量", pid)
}
