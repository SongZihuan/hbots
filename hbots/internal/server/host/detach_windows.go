//go:build windows

package host

import "syscall"

func detachSysProcAttr() *syscall.SysProcAttr { return &syscall.SysProcAttr{HideWindow: true} }
