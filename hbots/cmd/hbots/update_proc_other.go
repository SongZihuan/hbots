//go:build !linux && !darwin && !windows

package main

import "fmt"

// readProcessArgs 在不支持的平台上返回无法读取进程参数的错误。
func readProcessArgs(pid int) ([]string, error) {
	return nil, fmt.Errorf("当前平台无法读取进程 %d 的启动参数", pid)
}

// readProcessEnv 在不支持的平台上返回无法读取进程环境变量的错误。
func readProcessEnv(pid int) (map[string]string, error) {
	return nil, fmt.Errorf("当前平台无法读取进程 %d 的环境变量", pid)
}
