package tui

import (
	"testing"

	"github.com/spf13/cobra"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
)

func testBuildRoot(_ *ExecHooks) *cobra.Command {
	root := &cobra.Command{Use: "botgate"}
	demoCmd := &cobra.Command{Use: "demo", Short: "Demo env"}
	srvCmd := &cobra.Command{Use: "server", Short: "Server"}
	srvCmd.AddCommand(&cobra.Command{Use: "init", Short: "Init workspace"})
	srvCmd.AddCommand(&cobra.Command{Use: "run", Short: "Run server"})
	cliCmd := &cobra.Command{Use: "client", Short: "Client"}
	cliCmd.PersistentFlags().String("as", "", "Actor shortcut")
	cliCmd.PersistentFlags().String("format", "auto", "Output format")

	meCmd := &cobra.Command{Use: "me", Short: "Query identity", RunE: func(*cobra.Command, []string) error { return nil }}
	worksCmd := &cobra.Command{Use: "works", Short: "List works", RunE: func(*cobra.Command, []string) error { return nil }}
	worksCmd.Flags().Bool("all", false, "Include completed")
	inboxCmd := &cobra.Command{Use: "inbox", Short: "Inbox messages", RunE: func(*cobra.Command, []string) error { return nil }}
	inboxCmd.AddCommand(&cobra.Command{Use: "watch", Short: "Watch SSE", RunE: func(*cobra.Command, []string) error { return nil }})

	execCmd := &cobra.Command{Use: "cmd <pipeline>", Short: "Execute command"}
	execCmd.Flags().StringArrayP("input", "i", nil, "Input k=v")
	queryCmd := &cobra.Command{Use: "query <pipeline>", Short: "Execute query"}
	approveCmd := &cobra.Command{Use: "approve <work_id>", Short: "Approve work"}

	cliCmd.AddCommand(meCmd, worksCmd, inboxCmd, execCmd, queryCmd, approveCmd)
	demoCmd.AddCommand(srvCmd, cliCmd)
	root.AddCommand(demoCmd)
	return root
}

func TestCompleterThreeLayers(t *testing.T) {
	c := NewCompleter(testBuildRoot)
	c.SetPipelines([]gate.Pipeline{
		{Name: "send-notice", Kind: gate.KindCommand, Mode: gate.ModeAsync, Description: "Approval notice", Inputs: map[string]string{"to": "string", "subject": "string"}},
		{Name: "auth.me", Kind: gate.KindQuery, Mode: gate.ModeSync, Description: "Current identity"},
	})
	c.SetWorks([]WorkSummary{
		{ID: "wrk_101", Status: "pending", Prompt: "Approve email"},
		{ID: "wrk_102", Status: "replied", Prompt: "Old ticket"},
	})

	// Layer 0: slash command.
	slashRes := c.Suggest("/g", 2)
	if len(slashRes.Items) == 0 || slashRes.Items[0].InsertText != "/guide" {
		t.Fatalf("expected /guide suggestion, got %#v", slashRes.Items)
	}

	// Layer 1: Short demo-scoped subcommands (`server ` and `demo server ` behave identically).
	srvRes := c.Suggest("server ", len("server "))
	if len(srvRes.Items) != 2 {
		t.Fatalf("expected init and run subcommands for 'server ', got %#v", srvRes.Items)
	}
	srvFullRes := c.Suggest("demo server ", len("demo server "))
	if len(srvFullRes.Items) != 2 {
		t.Fatalf("expected init and run subcommands for 'demo server ', got %#v", srvFullRes.Items)
	}

	// Layer 2a: cmd filters to command pipelines only (both short & full pasted).
	cmdPipe := c.Suggest("client cmd ", len("client cmd "))
	if len(cmdPipe.Items) != 1 || cmdPipe.Items[0].InsertText != "send-notice" {
		t.Fatalf("expected only send-notice for 'client cmd ', got %#v", cmdPipe.Items)
	}
	cmdFull := c.Suggest("botgate demo client cmd ", len("botgate demo client cmd "))
	if len(cmdFull.Items) != 1 || cmdFull.Items[0].InsertText != "send-notice" {
		t.Fatalf("expected only send-notice for pasted full command, got %#v", cmdFull.Items)
	}

	// Layer 2b: -i input keys exclude already-supplied keys.
	inStr := "client cmd send-notice -i to=a@b.com -i "
	inRes := c.Suggest(inStr, len(inStr))
	if len(inRes.Items) != 1 || inRes.Items[0].InsertText != "subject=" {
		t.Fatalf("expected remaining input subject=, got %#v", inRes.Items)
	}

	// Layer 3: approve lists pending works only.
	workStr := "client approve "
	workRes := c.Suggest(workStr, len(workStr))
	if len(workRes.Items) != 1 || workRes.Items[0].InsertText != "wrk_101" {
		t.Fatalf("expected only pending wrk_101, got %#v", workRes.Items)
	}

	// Proactive flags: `client me ` suggests --as first without typing `-`.
	meRes := c.Suggest("client me ", len("client me "))
	if len(meRes.Items) == 0 || meRes.Items[0].InsertText != "--as" {
		t.Fatalf("expected --as as first suggestion after 'client me ', got %#v", meRes.Items)
	}

	// Used non-repeatable flag (--as) is hidden after being supplied.
	meUsedRes := c.Suggest("client me --as bot ", len("client me --as bot "))
	for _, it := range meUsedRes.Items {
		if it.InsertText == "--as" {
			t.Fatalf("expected --as hidden after already supplied, got %#v", meUsedRes.Items)
		}
	}

	// Without trailing space, `client me` previews flags in ContextHint.
	meNoSpace := c.Suggest("client me", len("client me"))
	if len(meNoSpace.ContextHint) == 0 || !containsSubstr(meNoSpace.ContextHint, "--as") {
		t.Fatalf("expected flag preview with --as in ContextHint for 'client me', got %q", meNoSpace.ContextHint)
	}

	// `client works ` suggests --as first and --all right after.
	worksRes := c.Suggest("client works ", len("client works "))
	if len(worksRes.Items) < 2 || worksRes.Items[0].InsertText != "--as" || worksRes.Items[1].InsertText != "--all" {
		t.Fatalf("expected [--as, --all, ...] after 'client works ', got %#v", worksRes.Items)
	}

	// `client inbox ` shows subcommand `watch` AND proactive `--as`.
	inboxRes := c.Suggest("client inbox ", len("client inbox "))
	var hasWatch, hasAs bool
	for _, it := range inboxRes.Items {
		if it.InsertText == "watch" {
			hasWatch = true
		}
		if it.InsertText == "--as" {
			hasAs = true
		}
	}
	if !hasWatch || !hasAs {
		t.Fatalf("expected both watch and --as after 'client inbox ', got %#v", inboxRes.Items)
	}

	// `client cmd send-notice ` suggests remaining `-i key=` shorthands AND `--as`.
	snRes := c.Suggest("client cmd send-notice ", len("client cmd send-notice "))
	if len(snRes.Items) < 3 || snRes.Items[0].InsertText != "-i subject=" || snRes.Items[1].InsertText != "-i to=" || snRes.Items[2].InsertText != "--as" {
		t.Fatalf("expected [-i subject=, -i to=, --as, ...], got %#v", snRes.Items)
	}

	// After `-i to=a@b.com `, `-i to=` is omitted while `-i subject=` and `--as` remain.
	snUsed := "client cmd send-notice -i to=a@b.com "
	snUsedRes := c.Suggest(snUsed, len(snUsed))
	for _, it := range snUsedRes.Items {
		if it.InsertText == "-i to=" {
			t.Fatalf("expected already-provided '-i to=' omitted, got %#v", snUsedRes.Items)
		}
	}
}

func containsSubstr(s, sub string) bool {
	return len(sub) <= len(s) && func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	}()
}
