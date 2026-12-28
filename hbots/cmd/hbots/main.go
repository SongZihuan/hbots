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

// version is the CLI version printed by `hbots version` and `--version`.
// Release builds may override it with -ldflags "-X main.version=...".
var version = "0.0.0-dev"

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
