//go:build windows

package daemon

import (
	"os"
	"syscall"
)

// Windows 创建隐藏新进程组子进程所需的标志常量。
const (
	createNewProcessGroup = 0x00000200
	createNoWindow        = 0x08000000
)

// detachSysProcAttr 返回隐藏窗口并创建新进程组的 Windows 子进程属性。
func detachSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow | createNewProcessGroup}
}

// chmodUnix 在 Windows 平台上为空操作。
func chmodUnix(string, os.FileMode) error { return nil }
