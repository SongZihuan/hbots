//go:build !windows

package host

import "syscall"

func detachSysProcAttr() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setsid: true} }

func requestServiceExit(error) {
	_ = syscall.Kill(syscall.Getpid(), syscall.SIGTERM)
}
