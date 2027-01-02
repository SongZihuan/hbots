//go:build windows

package app

import "os"

// requestServiceExit 在 Windows 平台根据服务退出错误调用 os.Exit 报告退出码。
func requestServiceExit(err error) {
	if err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}
