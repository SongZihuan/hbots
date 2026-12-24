//go:build !windows

package daemon

import (
	"os"
	"syscall"
)

func detachSysProcAttr() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setsid: true} }

func chmodUnix(path string, mode os.FileMode) error { return os.Chmod(path, mode) }
