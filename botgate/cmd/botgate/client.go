package main

import (
	"github.com/spf13/cobra"

	"github.com/SongZihuan/hbots/botgate/cmd/botgate/render"
	"github.com/SongZihuan/hbots/botgate/cmd/botgate/tui"
	"github.com/SongZihuan/hbots/botgate/pkg/client/httpapi"
)

// clientProvider constructs a protocol-level httpapi.Client from the active CLI flags.
type clientProvider func() (*httpapi.Client, error)

// responseHandler routes API responses either to TUI hooks or formatted CLI stdout.
type responseHandler func(cmd *cobra.Command, meta render.ResponseMeta, resp *httpapi.Response, err error) error

// newProtocolCommands returns the transport-generic client subcommands (cmd, query)
// backed by pkg/client/httpapi, reusable across both `botgate demo client` and future `botgate client`.
func newProtocolCommands(getClient clientProvider, hooks *tui.ExecHooks, actorOf func() string, formatOf func() string) []*cobra.Command {
	respond := func(cmd *cobra.Command, meta render.ResponseMeta, resp *httpapi.Response, err error) error {
		fmtMode := "auto"
		if formatOf != nil {
			fmtMode = formatOf()
		}
		return handleResponse(cmd, hooks, fmtMode, meta, resp, err)
	}
	return []*cobra.Command{
		newExecuteCmd(getClient, respond, actorOf, "cmd", []string{"command", "request"}, false, "Execute a Command pipeline (sync or async)"),
		newExecuteCmd(getClient, respond, actorOf, "query", nil, true, "Execute a read-only Query pipeline (sync)"),
	}
}

func newExecuteCmd(getClient clientProvider, respond responseHandler, actorOf func() string, use string, aliases []string, isQuery bool, short string) *cobra.Command {
	var rawInputs []string
	cmd := &cobra.Command{
		Use:     use + " <pipeline>",
		Aliases: aliases,
		Short:   short,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			inputs, err := parseKVPairs(rawInputs)
			if err != nil {
				return err
			}
			c, err := getClient()
			if err != nil {
				return err
			}
			actor := ""
			if actorOf != nil {
				actor = actorOf()
			}
			meta := render.ResponseMeta{
				Command:  use,
				Pipeline: args[0],
				Actor:    actor,
			}
			if isQuery {
				resp, err := c.Query(cmd.Context(), args[0], inputs)
				return respond(cmd, meta, resp, err)
			}
			resp, err := c.Command(cmd.Context(), args[0], inputs)
			return respond(cmd, meta, resp, err)
		},
	}

	cmd.Flags().StringArrayVarP(&rawInputs, "input", "i", nil, "Pipeline input key=value (repeatable)")
	return cmd
}
