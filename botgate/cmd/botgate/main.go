package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/mattn/go-isatty"
	"github.com/spf13/cobra"

	"github.com/SongZihuan/hbots/botgate/cmd/botgate/render"
	"github.com/SongZihuan/hbots/botgate/cmd/botgate/tui"
	"github.com/SongZihuan/hbots/botgate/pkg/client/httpapi"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	root := newRootCmd(nil)
	if err := root.ExecuteContext(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func newRootCmd(hooks *tui.ExecHooks) *cobra.Command {
	root := &cobra.Command{
		Use:           "botgate",
		Short:         "BotGate — Zero-Secret Out-of-Band Gateway for AI Agents & Humans",
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	root.AddCommand(
		newDemoCmd(hooks),
	)
	if hooks == nil {
		root.AddCommand(
			newInitCmd(),
			newServeCmd(),
			newProdClientCmd(),
			newValidateCmd(),
			newTokenCmd(),
		)
	}

	return root
}

func parseKVPairs(pairs []string) (map[string]any, error) {
	out := make(map[string]any, len(pairs))
	for _, v := range pairs {
		parts := strings.SplitN(v, "=", 2)
		if len(parts) != 2 {
			return nil, fmt.Errorf("expected key=value, got %q", v)
		}
		out[parts[0]] = parts[1]
	}
	return out, nil
}

func handleResponse(cmd *cobra.Command, hooks *tui.ExecHooks, format string, meta render.ResponseMeta, resp *httpapi.Response, err error) error {
	if hooks != nil && hooks.OnResponse != nil {
		return hooks.OnResponse(meta, resp, err)
	}
	usePretty := false
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "pretty":
		usePretty = true
	case "json":
		usePretty = false
	default:
		usePretty = isatty.IsTerminal(os.Stdout.Fd())
	}
	if usePretty {
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), render.RenderResponse(meta, resp, err, 100))
		if err != nil {
			// Error already formatted richly above; return silent sentinel? Preserve exit error contract.
			return err
		}
		return nil
	}
	if resp != nil {
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), resp.PrettyJSON())
	}
	return err
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func envDurationOr(key string, fallback time.Duration) time.Duration {
	if v := os.Getenv(key); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
	}
	return fallback
}
