//go:build !windows

package app

import "syscall"

func detachSysProcAttr() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setsid: true} }

func requestServiceExit(error) {}
