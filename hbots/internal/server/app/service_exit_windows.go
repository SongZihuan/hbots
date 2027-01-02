//go:build windows

package app

import "os"

func requestServiceExit(err error) {
	if err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}
