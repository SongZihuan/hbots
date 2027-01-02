//go:build windows

package daemon

import (
	"errors"
	"os"
	"syscall"
	"unsafe"
)

// Windows kernel32.dll 中文件锁 API 的延迟加载过程句柄。
var (
	kernel32         = syscall.NewLazyDLL("kernel32.dll")
	procLockFileEx   = kernel32.NewProc("LockFileEx")
	procUnlockFileEx = kernel32.NewProc("UnlockFileEx")
)

// Windows LockFileEx 标志与锁冲突错误码常量。
const (
	lockfileExclusiveLock   = 0x00000002
	lockfileFailImmediately = 0x00000001
	errLockViolation        = syscall.Errno(33) // ERROR_LOCK_VIOLATION
)

// tryLockFile 在 Windows 平台上使用 LockFileEx 尝试非阻塞排他加锁。
func tryLockFile(f *os.File) (bool, error) {
	var ol syscall.Overlapped
	r1, _, err := procLockFileEx.Call(
		f.Fd(),
		uintptr(lockfileExclusiveLock|lockfileFailImmediately),
		0,
		1,
		0,
		uintptr(unsafe.Pointer(&ol)),
	)
	if r1 == 0 {
		if errors.Is(err, errLockViolation) || errors.Is(err, syscall.ERROR_IO_PENDING) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// unlockFile 在 Windows 平台上使用 UnlockFileEx 释放文件锁。
func unlockFile(f *os.File) error {
	var ol syscall.Overlapped
	r1, _, err := procUnlockFileEx.Call(
		f.Fd(),
		0,
		1,
		0,
		uintptr(unsafe.Pointer(&ol)),
	)
	if r1 == 0 {
		return err
	}
	return nil
}
