//go:build !windows

package daemon

import (
	"os"
	"syscall"
)

// detachSysProcAttr 返回用于将后台子进程与当前会话分离的进程属性。
func detachSysProcAttr() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setsid: true} }

// chmodUnix 在非 Windows 平台上修改文件权限位。
func chmodUnix(path string, mode os.FileMode) error { return os.Chmod(path, mode) }
