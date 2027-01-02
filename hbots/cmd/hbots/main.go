package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"
)

// version 是 `hbots version` 与 `--version` 打印的 CLI 版本号，
// 发布构建可通过 -ldflags "-X main.version=..." 覆写。
var version = "0.0.0-dev"

// main 是 hbots CLI 入口，负责监听退出信号、执行根命令并按退出码退出进程。
func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	root := newRootCmd()
	if err := root.ExecuteContext(ctx); err != nil {
		var se interface{ Silent() bool }
		if !errors.As(err, &se) || !se.Silent() {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
		}
		code := ExitError
		var ec interface{ ExitCode() int }
		if errors.As(err, &ec) && ec.ExitCode() != 0 {
			code = ec.ExitCode()
		}
		os.Exit(code)
	}
}

// newRootCmd 构造并注册 hbots 全部顶层子命令。
func newRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:           "hbots",
		Short:         "HBots — 面向人与 AI 协同的命令行与审批工作台",
		Version:       version,
		Args:          cobra.NoArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return launchBareTUI(cmd)
		},
	}

	root.AddCommand(
		newServerCmd(),
		newOpsCmd(),
		newClientCmd(),
		newVersionCmd(),
		newUpdateCmd(),
		newDoctorCmd(),
	)

	return root
}
