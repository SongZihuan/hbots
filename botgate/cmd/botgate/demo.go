package main

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/mattn/go-isatty"
	"github.com/spf13/cobra"

	"github.com/SongZihuan/hbots/botgate/cmd/botgate/render"
	"github.com/SongZihuan/hbots/botgate/cmd/botgate/tui"
	"github.com/SongZihuan/hbots/botgate/internal/demo"
	"github.com/SongZihuan/hbots/botgate/pkg/client/httpapi"
	channelsvc "github.com/SongZihuan/hbots/botgate/pkg/services/channel"
)

func newDemoCmd(hooks *tui.ExecHooks) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "demo",
		Short: "Run and interact with an isolated BotGate demo environment (interactive TUI on TTY)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if hooks != nil || !isatty.IsTerminal(os.Stdin.Fd()) || !isatty.IsTerminal(os.Stdout.Fd()) {
				return cmd.Help()
			}
			return tui.Run(cmd.Context(), tui.Config{
				BuildRootCmd:      newRootCmd,
				DefaultDir:        demo.DefaultDir,
				DefaultServerURL:  demo.DefaultServerURL,
				DefaultGatewayURL: demo.DefaultGatewayURL,
			})
		},
	}

	cmd.AddCommand(
		newDemoServerCmd(hooks),
		newDemoClientCmd(hooks),
	)

	return cmd
}

func newDemoServerCmd(hooks *tui.ExecHooks) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "server",
		Short: "Initialize and run the isolated BotGate demo server",
	}

	cmd.AddCommand(
		newDemoServerInitCmd(hooks),
		newDemoServerRunCmd(hooks),
	)

	return cmd
}

func newDemoServerInitCmd(hooks *tui.ExecHooks) *cobra.Command {
	var (
		dir     string
		setList []string
	)
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Initialize an isolated demo server workspace (config, DBs, demo identities, starter pipelines)",
		Example: `  botgate demo server init
  botgate demo server init --dir ./.botgate-demo
  botgate demo server init --set server.http.addr=:9090`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			summary, err := demo.Init(cmd.Context(), dir, setList)
			if err != nil {
				return err
			}
			if hooks != nil && hooks.OnInitSummary != nil {
				return hooks.OnInitSummary(summary)
			}

			out := cmd.OutOrStdout()
			_, _ = fmt.Fprintf(out, "Initialized BotGate demo workspace:\n")
			_, _ = fmt.Fprintf(out, "  Workspace: %s\n", summary.Layout.Dir)
			_, _ = fmt.Fprintf(out, "  Config:    %s\n", summary.Layout.ConfigPath)
			_, _ = fmt.Fprintf(out, "  Core DB:   %s\n", summary.DBPath)
			if summary.AuthDBPath != "" {
				_, _ = fmt.Fprintf(out, "  Auth DB:   %s\n", summary.AuthDBPath)
			}
			_, _ = fmt.Fprintf(out, "  Pipelines: %s (%d newly written)\n\n", summary.PipelinesDir, summary.PipelinesWritten)
			_, _ = fmt.Fprintln(out, "Demo Identities seeded in auth.db:")
			_, _ = fmt.Fprintf(out, "  Bot     : id=%-15s token=%-18s roles=[bot,sales]        (--as bot)\n", demo.DemoBotID, demo.DemoBotToken)
			_, _ = fmt.Fprintf(out, "  Human   : id=%-15s token=%-18s roles=[human,ops-approver] (--as human)\n", demo.DemoHumanID, demo.DemoHumanToken)
			_, _ = fmt.Fprintf(out, "  Webhook : id=%-15s token=%-18s roles=[system,webhook]    (hmac=%s)\n", demo.DemoWebhookID, demo.DemoWebhookToken, demo.DemoWebhookSecret)
			_, _ = fmt.Fprintln(out, "\nQuick try:")
			_, _ = fmt.Fprintln(out, "  1) botgate demo server run")
			_, _ = fmt.Fprintln(out, "  2) botgate demo client me --as bot")
			_, _ = fmt.Fprintln(out, "  3) botgate demo client cmd quick-echo --as bot -i text=\"hello botgate\"")
			_, _ = fmt.Fprintln(out, "  4) botgate demo client cmd send-notice --as bot -i to=alice@example.com -i subject=Hello -i body=Hi")
			_, _ = fmt.Fprintln(out, "  5) botgate demo client works --as human")
			_, _ = fmt.Fprintln(out, "  6) botgate demo client approve <work_id> --as human -m LGTM")
			_, _ = fmt.Fprintln(out, "  7) botgate demo client inbox --as bot")
			return nil
		},
	}

	cmd.Flags().StringVar(&dir, "dir", demo.DefaultDir, "Demo workspace directory (holds config, data, and pipelines)")
	cmd.Flags().StringArrayVar(&setList, "set", nil, "Override any config key via key=value (repeatable)")
	return cmd
}

func newDemoServerRunCmd(hooks *tui.ExecHooks) *cobra.Command {
	var (
		dir         string
		configFile  string
		gatewayAddr string
		setList     []string
	)
	cmd := &cobra.Command{
		Use:   "run",
		Short: "Start the BotGate server and demo peripheral gateway using the demo workspace",
		Example: `  botgate demo server run
  botgate demo server run --dir ./.botgate-demo
  botgate demo server run --gateway-addr :8081
  botgate demo server run --set server.http.addr=:9090
  botgate demo server run -c custom-demo.yaml`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if hooks != nil && hooks.OnServe != nil {
				return hooks.OnServe(cmd.Context(), tui.ServeRequest{
					Dir:         dir,
					ConfigFile:  configFile,
					GatewayAddr: gatewayAddr,
					SetList:     setList,
				})
			}
			return demo.Serve(cmd.Context(), dir, configFile, gatewayAddr, setList)
		},
	}

	cmd.Flags().StringVar(&dir, "dir", demo.DefaultDir, "Demo workspace directory")
	cmd.Flags().StringVarP(&configFile, "config", "c", "", "Explicit config file path (defaults to <dir>/config.yaml)")
	cmd.Flags().StringVar(&gatewayAddr, "gateway-addr", demo.DefaultGatewayAddr, "Demo peripheral gateway listen address (/channel/*, /webhook/*)")
	cmd.Flags().StringArrayVar(&setList, "set", nil, "Override any config key via key=value (repeatable)")
	return cmd
}

type demoClientFlags struct {
	Server  string
	Gateway string
	Token   string
	As      string
	Format  string
	Timeout time.Duration
}

func (f *demoClientFlags) actorLabel() string {
	if s := strings.TrimSpace(f.As); s != "" {
		return s
	}
	return ""
}

func (f *demoClientFlags) buildDemoClient() (*demo.Client, error) {
	token, err := demo.ResolveToken(f.As, f.Token)
	if err != nil {
		return nil, err
	}
	return demo.NewClient(httpapi.Config{
		BaseURL: f.Server,
		Token:   token,
		Timeout: f.Timeout,
	}, f.Gateway), nil
}

func (f *demoClientFlags) buildProtocolClient() (*httpapi.Client, error) {
	dc, err := f.buildDemoClient()
	if err != nil {
		return nil, err
	}
	return dc.Client, nil
}

func newDemoClientCmd(hooks *tui.ExecHooks) *cobra.Command {
	flags := &demoClientFlags{
		Server:  envOr("BOTGATE_CLI_SERVER", demo.DefaultServerURL),
		Gateway: envOr("BOTGATE_CLI_GATEWAY", demo.DefaultGatewayURL),
		Token:   os.Getenv("BOTGATE_CLI_TOKEN"),
		Format:  "auto",
		Timeout: envDurationOr("BOTGATE_CLI_TIMEOUT", httpapi.DefaultTimeout),
	}

	cmd := &cobra.Command{
		Use:   "client",
		Short: "Send requests to a running BotGate demo server",
	}

	cmd.PersistentFlags().StringVar(&flags.Server, "server", flags.Server, "BotGate core server URL (env: BOTGATE_CLI_SERVER)")
	cmd.PersistentFlags().StringVar(&flags.Gateway, "gateway", flags.Gateway, "Demo peripheral gateway URL (env: BOTGATE_CLI_GATEWAY)")
	cmd.PersistentFlags().StringVar(&flags.Token, "token", flags.Token, "Agent token (env: BOTGATE_CLI_TOKEN)")
	cmd.PersistentFlags().StringVar(&flags.As, "as", "", "Demo actor shortcut: bot (sales-bot) or human (ops-lead)")
	cmd.PersistentFlags().StringVar(&flags.Format, "format", flags.Format, "Output format: auto, pretty, or json")
	cmd.PersistentFlags().DurationVar(&flags.Timeout, "timeout", flags.Timeout, "HTTP client timeout (env: BOTGATE_CLI_TIMEOUT)")

	// Protocol-level commands reused from pkg/client/httpapi (cmd, query).
	cmd.AddCommand(newProtocolCommands(
		flags.buildProtocolClient,
		hooks,
		flags.actorLabel,
		func() string { return flags.Format },
	)...)

	// Demo-specific pipeline sugar & peripheral gateway commands.
	cmd.AddCommand(
		newDemoEventCmd(flags, hooks),
		newDemoMeCmd(flags, hooks),
		newDemoInboxCmd(flags, hooks),
		newDemoWorksCmd(flags, hooks),
		newDemoReplyCmd(flags, hooks),
		newDemoDecisionCmd(flags, hooks, "approve"),
		newDemoDecisionCmd(flags, hooks, "reject"),
	)

	return cmd
}

func newDemoEventCmd(flags *demoClientFlags, hooks *tui.ExecHooks) *cobra.Command {
	var (
		matchKey  string
		rawFields []string
	)
	cmd := &cobra.Command{
		Use:   "event <event_name>",
		Short: "Emit an external webhook event via the demo gateway (=> POST /webhook/<event>)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			fields, err := parseKVPairs(rawFields)
			if err != nil {
				return err
			}
			c, err := flags.buildDemoClient()
			if err != nil {
				return err
			}
			resp, err := c.EmitEvent(cmd.Context(), args[0], matchKey, fields)
			return handleResponse(cmd, hooks, flags.Format, render.ResponseMeta{
				Command:  "event",
				Pipeline: args[0],
				Actor:    "webhook",
			}, resp, err)
		},
	}

	cmd.Flags().StringVar(&matchKey, "match-key", "", "Match key for routing")
	cmd.Flags().StringArrayVarP(&rawFields, "field", "f", nil, "Payload field key=value (repeatable)")
	return cmd
}

func newDemoMeCmd(flags *demoClientFlags, hooks *tui.ExecHooks) *cobra.Command {
	return &cobra.Command{
		Use:   "me",
		Short: "Query current identity (=> query auth.me)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := flags.buildDemoClient()
			if err != nil {
				return err
			}
			resp, err := c.Me(cmd.Context())
			return handleResponse(cmd, hooks, flags.Format, render.ResponseMeta{
				Command:  "me",
				Pipeline: "auth.me",
				Actor:    flags.actorLabel(),
			}, resp, err)
		},
	}
}

func newDemoInboxCmd(flags *demoClientFlags, hooks *tui.ExecHooks) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "inbox",
		Short: "Query inbox messages (=> query inbox.list) or watch live SSE stream",
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := flags.buildDemoClient()
			if err != nil {
				return err
			}
			resp, err := c.Inbox(cmd.Context())
			return handleResponse(cmd, hooks, flags.Format, render.ResponseMeta{
				Command:  "inbox",
				Pipeline: "inbox.list",
				Actor:    flags.actorLabel(),
			}, resp, err)
		},
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "watch",
		Short: "Subscribe to live inbox notifications via SSE (=> GET /channel/sse)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if hooks != nil && hooks.OnWatchInbox != nil {
				token, err := demo.ResolveToken(flags.As, flags.Token)
				if err != nil {
					return err
				}
				actor := flags.actorLabel()
				if actor == "" {
					actor = "agent"
				}
				return hooks.OnWatchInbox(cmd.Context(), tui.WatchRequest{
					ServerURL:  flags.Server,
					GatewayURL: flags.Gateway,
					Token:      token,
					ActorLabel: actor,
					Timeout:    flags.Timeout,
				})
			}
			c, err := flags.buildDemoClient()
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			return c.WatchInbox(cmd.Context(), func(ev channelsvc.SSEEvent) error {
				if ev.ID != "" {
					_, _ = fmt.Fprintf(out, "[%s] id=%s %s\n", ev.Event, ev.ID, ev.Data)
				} else {
					_, _ = fmt.Fprintf(out, "[%s] %s\n", ev.Event, ev.Data)
				}
				return nil
			})
		},
	})
	return cmd
}

func newDemoWorksCmd(flags *demoClientFlags, hooks *tui.ExecHooks) *cobra.Command {
	var all bool
	cmd := &cobra.Command{
		Use:   "works",
		Short: "List work items (=> query work.list)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := flags.buildDemoClient()
			if err != nil {
				return err
			}
			resp, err := c.Works(cmd.Context(), all)
			return handleResponse(cmd, hooks, flags.Format, render.ResponseMeta{
				Command:  "works",
				Pipeline: "work.list",
				Actor:    flags.actorLabel(),
			}, resp, err)
		},
	}
	cmd.Flags().BoolVar(&all, "all", false, "Include completed works")
	return cmd
}

func newDemoReplyCmd(flags *demoClientFlags, hooks *tui.ExecHooks) *cobra.Command {
	var rawFields []string
	cmd := &cobra.Command{
		Use:   "reply <work_id>",
		Short: "Reply to a work item (=> cmd work.reply)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			fields, err := parseKVPairs(rawFields)
			if err != nil {
				return err
			}
			c, err := flags.buildDemoClient()
			if err != nil {
				return err
			}
			resp, err := c.Reply(cmd.Context(), args[0], fields)
			return handleResponse(cmd, hooks, flags.Format, render.ResponseMeta{
				Command:  "reply",
				Pipeline: "work.reply",
				Actor:    flags.actorLabel(),
			}, resp, err)
		},
	}
	cmd.Flags().StringArrayVarP(&rawFields, "field", "f", nil, "Reply field key=value (repeatable)")
	return cmd
}

func newDemoDecisionCmd(flags *demoClientFlags, hooks *tui.ExecHooks, decision string) *cobra.Command {
	var comment string
	cmd := &cobra.Command{
		Use:   decision + " <work_id>",
		Short: fmt.Sprintf("%s a work item (=> cmd work.reply decision=%s)", decision, decision),
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := flags.buildDemoClient()
			if err != nil {
				return err
			}
			var (
				resp *httpapi.Response
			)
			if decision == "approve" {
				resp, err = c.Approve(cmd.Context(), args[0], comment)
			} else {
				resp, err = c.Reject(cmd.Context(), args[0], comment)
			}
			return handleResponse(cmd, hooks, flags.Format, render.ResponseMeta{
				Command:  decision,
				Pipeline: "work.reply",
				Actor:    flags.actorLabel(),
			}, resp, err)
		},
	}
	cmd.Flags().StringVarP(&comment, "comment", "m", "", "Optional comment")
	return cmd
}
