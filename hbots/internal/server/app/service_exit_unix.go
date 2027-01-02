//go:build !windows

package app

// requestServiceExit 在非 Windows 平台上为空操作。
func requestServiceExit(error) {}
