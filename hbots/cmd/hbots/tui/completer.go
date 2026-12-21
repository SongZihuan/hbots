package tui

import (
	"fmt"
	"sort"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
)

// Suggestion represents one autocomplete item shown in the floating hint popup.
type Suggestion struct {
	InsertText   string
	Label        string
	Tag          string
	Description  string
	ReplaceStart int
	ReplaceEnd   int
	AddSpace     bool
}

// SuggestionResult contains popup items plus an optional inline context hint bar.
type SuggestionResult struct {
	Items       []Suggestion
	ContextHint string
}

// WorkSummary caches pending work metadata for dynamic approve/reject/reply suggestions.
type WorkSummary struct {
	ID       string
	Status   string
	Assignee string
	Prompt   string
}

type slashCommandSpec struct {
	Name string
	Desc string
	Subs []slashCommandSpec
}

var slashCommands = []slashCommandSpec{
	{
		Name: "/guide",
		Desc: "Toggle guide panel or navigate chapters/steps",
		Subs: []slashCommandSpec{
			{Name: "toggle", Desc: "Show or hide the guide panel"},
			{Name: "show", Desc: "Open the guide panel"},
			{Name: "hide", Desc: "Hide the guide panel"},
			{Name: "next", Desc: "Advance to next step"},
			{Name: "prev", Desc: "Go back to previous step"},
			{Name: "fill", Desc: "Fill current step command into input"},
			{Name: "chapter", Desc: "Jump to chapter number (1-based)"},
		},
	},
	{
		Name: "/logs",
		Desc: "Toggle embedded server & workflow log drawer",
	},
	{
		Name: "/raw",
		Desc: "Toggle raw JSON vs structured Lip Gloss cards",
	},
	{
		Name: "/server",
		Desc: "Inspect or control the background demo server",
		Subs: []slashCommandSpec{
			{Name: "status", Desc: "Show server status and URLs"},
			{Name: "stop", Desc: "Gracefully stop the background demo server"},
		},
	},
	{
		Name: "/watch",
		Desc: "Manage background inbox SSE subscriptions",
		Subs: []slashCommandSpec{
			{Name: "status", Desc: "List active SSE subscriptions"},
			{Name: "stop", Desc: "Stop all or one SSE subscription (/watch stop <actor>)"},
		},
	},
	{
		Name: "/clear",
		Desc: "Clear timeline output",
	},
	{
		Name: "/help",
		Desc: "Show TUI slash commands and keyboard shortcuts",
	},
	{
		Name: "/quit",
		Desc: "Stop background services and exit TUI",
	},
}

// Completer implements 3-layer real-time hints:
//  0. TUI `/` meta commands
//  1. Cobra command tree & flags
//  2. Live `pipeline.list` metadata (kind/mode, description, inputs)
//  3. Live pending `work.list` IDs for approve/reject/reply
type Completer struct {
	buildRoot func(*ExecHooks) *cobra.Command
	pipelines []gate.Pipeline
	works     []WorkSummary
}

// NewCompleter creates a Completer backed by buildRoot.
func NewCompleter(buildRoot func(*ExecHooks) *cobra.Command) *Completer {
	return &Completer{buildRoot: buildRoot}
}

// SetPipelines updates cached pipeline metadata for semantic suggestions.
func (c *Completer) SetPipelines(pipes []gate.Pipeline) {
	cp := make([]gate.Pipeline, len(pipes))
	copy(cp, pipes)
	sort.Slice(cp, func(i, j int) bool { return cp[i].Name < cp[j].Name })
	c.pipelines = cp
}

// SetWorks updates cached pending work items for work ID completion.
func (c *Completer) SetWorks(works []WorkSummary) {
	cp := make([]WorkSummary, len(works))
	copy(cp, works)
	c.works = cp
}

// Suggest computes popup suggestions and an optional signature hint for input at cursor.
func (c *Completer) Suggest(input string, cursor int) SuggestionResult {
	tok := TokenContext(input, cursor)

	// Layer 0: `/` TUI meta commands.
	if (len(tok.Completed) == 0 && strings.HasPrefix(tok.Current, "/")) ||
		(len(tok.Completed) > 0 && strings.HasPrefix(tok.Completed[0], "/")) {
		return c.suggestSlash(tok)
	}

	if c.buildRoot == nil {
		return SuggestionResult{}
	}

	// Scope introspection under `demo`, stripping optional leading `hbots` /
	// legacy `botgate` / `demo` while preserving ReplaceStart/ReplaceEnd rune
	// indices in the original input.
	completed := tok.Completed
	if len(completed) > 0 && (completed[0] == "hbots" || completed[0] == "botgate") {
		completed = completed[1:]
	}
	if len(completed) > 0 && completed[0] == "demo" {
		completed = completed[1:]
	}

	root := c.buildRoot(nil)
	scope := root
	if demoCmd := findSubcommand(root, "demo"); demoCmd != nil {
		scope = demoCmd
	}
	if len(completed) == 0 && tok.Current == "" {
		return c.suggestSubcommands(scope, tok)
	}

	activeCmd, posArgs, lastFlag := walkCobra(scope, completed)

	// Actor alias completion immediately after `--as`.
	if lastFlag == "--as" {
		return SuggestionResult{
			Items: filterSuggestions([]Suggestion{
				{InsertText: "bot", Label: "bot", Tag: "[actor]", Description: "sales-bot (roles: bot, sales)", AddSpace: true},
				{InsertText: "human", Label: "human", Tag: "[actor]", Description: "ops-lead (roles: human, ops-approver)", AddSpace: true},
			}, tok),
			ContextHint: "Select demo actor shortcut (--as bot | --as human)",
		}
	}

	// Format flag completion after `--format`.
	if lastFlag == "--format" {
		return SuggestionResult{
			Items: filterSuggestions([]Suggestion{
				{InsertText: "auto", Label: "auto", Tag: "[format]", Description: "Pretty cards on TTY, JSON on pipe", AddSpace: true},
				{InsertText: "pretty", Label: "pretty", Tag: "[format]", Description: "Structured Lip Gloss output", AddSpace: true},
				{InsertText: "json", Label: "json", Tag: "[format]", Description: "Raw indented JSON", AddSpace: true},
			}, tok),
		}
	}

	// Layer 2b: pipeline input key completion right after `-i` / `--input`.
	if (lastFlag == "-i" || lastFlag == "--input") && (activeCmd.Name() == "cmd" || activeCmd.Name() == "query") && len(posArgs) >= 1 {
		if p, ok := c.findPipeline(posArgs[0]); ok {
			return c.suggestPipelineInputs(p, completed, tok)
		}
	}

	// Flag suggestions when typing `-...`.
	if strings.HasPrefix(tok.Current, "-") {
		return c.suggestFlags(activeCmd, completed, tok)
	}

	// Layer 2a: live pipeline completion for `cmd <pipeline>` / `query <pipeline>`.
	if activeCmd.Name() == "cmd" || activeCmd.Name() == "query" {
		if len(posArgs) == 0 {
			res := c.suggestPipelines(activeCmd.Name(), tok)
			if len(res.Items) > 0 {
				return res
			}
		} else {
			flagsRes := c.suggestFlags(activeCmd, completed, tok)
			if p, ok := c.findPipeline(posArgs[0]); ok {
				inputItems := c.pipelineShorthandInputs(p, completed, tok)
				items := append(inputItems, flagsRes.Items...)
				if len(items) > 20 {
					items = items[:20]
				}
				return SuggestionResult{
					Items:       items,
					ContextHint: formatPipelineHint(p),
				}
			}
			return flagsRes
		}
	}

	// Layer 3: live pending work_id completion for `approve` / `reject` / `reply`.
	if (activeCmd.Name() == "approve" || activeCmd.Name() == "reject" || activeCmd.Name() == "reply") && len(posArgs) == 0 {
		res := c.suggestWorks(activeCmd.Name(), tok)
		if len(res.Items) > 0 {
			return res
		}
	}

	// Demo webhook event suggestion for `client event <event_name>`.
	if activeCmd.Name() == "event" && len(posArgs) == 0 {
		evItems := filterSuggestions([]Suggestion{
			{InsertText: "webhook.customer_replied", Label: "webhook.customer_replied", Tag: "[event]", Description: "Demo customer reply event (cancels conditional-followup)", AddSpace: true},
		}, tok)
		if len(evItems) > 0 {
			return SuggestionResult{
				Items:       evItems,
				ContextHint: "Select or enter a webhook event name (e.g. webhook.customer_replied)",
			}
		}
	}

	// Layer 1: Cobra subcommands (and proactive flags for runnable commands that also have subcommands, e.g. `client inbox`).
	if len(activeCmd.Commands()) > 0 {
		res := c.suggestSubcommands(activeCmd, tok)
		if activeCmd.Runnable() && tok.Current == "" {
			flagItems := c.suggestFlags(activeCmd, completed, tok).Items
			res.Items = append(res.Items, flagItems...)
			if len(res.Items) > 20 {
				res.Items = res.Items[:20]
			}
		}
		if tok.Current != "" {
			if exact := findSubcommand(activeCmd, tok.Current); exact != nil && exact.Runnable() {
				res.ContextHint = formatCommandPreviewHint(exact)
			}
		}
		return res
	}

	// Leaf commands: proactively suggest unused flags & parameters even before typing `-`.
	return c.suggestFlags(activeCmd, completed, tok)
}

func (c *Completer) suggestSlash(tok ActiveToken) SuggestionResult {
	if len(tok.Completed) == 0 {
		items := make([]Suggestion, 0, len(slashCommands))
		for _, sc := range slashCommands {
			items = append(items, Suggestion{
				InsertText:  sc.Name,
				Label:       sc.Name,
				Tag:         "[tui]",
				Description: sc.Desc,
				AddSpace:    len(sc.Subs) > 0,
			})
		}
		return SuggestionResult{
			Items:       filterSuggestions(items, tok),
			ContextHint: "TUI controls start with '/' — omit '/' to run native Cobra CLI commands",
		}
	}

	head := tok.Completed[0]
	for _, sc := range slashCommands {
		if sc.Name != head {
			continue
		}
		if len(tok.Completed) == 1 && len(sc.Subs) > 0 {
			items := make([]Suggestion, 0, len(sc.Subs))
			for _, sub := range sc.Subs {
				items = append(items, Suggestion{
					InsertText:  sub.Name,
					Label:       sub.Name,
					Tag:         "[sub]",
					Description: sub.Desc,
					AddSpace:    sub.Name == "chapter" || (head == "/watch" && sub.Name == "stop"),
				})
			}
			return SuggestionResult{
				Items:       filterSuggestions(items, tok),
				ContextHint: sc.Name + " — " + sc.Desc,
			}
		}
		return SuggestionResult{ContextHint: sc.Name + " — " + sc.Desc}
	}
	return SuggestionResult{}
}

func (c *Completer) suggestSubcommands(cmd *cobra.Command, tok ActiveToken) SuggestionResult {
	subs := cmd.Commands()
	items := make([]Suggestion, 0, len(subs))
	for _, sub := range subs {
		if sub.Hidden || sub.Name() == "help" || sub.Name() == "completion" {
			continue
		}
		items = append(items, Suggestion{
			InsertText:  sub.Name(),
			Label:       sub.Name(),
			Tag:         "[cmd]",
			Description: sub.Short,
			AddSpace:    true,
		})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Label < items[j].Label })
	hint := ""
	if cmd.Name() != "hbots" && cmd.Short != "" {
		hint = cmd.CommandPath() + " — " + cmd.Short
	}
	return SuggestionResult{
		Items:       filterSuggestions(items, tok),
		ContextHint: hint,
	}
}

func (c *Completer) suggestFlags(cmd *cobra.Command, completed []string, tok ActiveToken) SuggestionResult {
	used := usedFlags(cmd, completed)
	type flagItem struct {
		s     Suggestion
		local bool
		name  string
	}
	var collected []flagItem
	seen := map[string]bool{}
	collect := func(fs *pflag.FlagSet, isLocal bool) {
		if fs == nil {
			return
		}
		fs.VisitAll(func(f *pflag.Flag) {
			if f.Hidden || f.Name == "help" || seen[f.Name] {
				return
			}
			if used[f.Name] && !isRepeatableFlag(f) {
				return
			}
			seen[f.Name] = true
			label := "--" + f.Name
			if f.Shorthand != "" {
				label = "-" + f.Shorthand + ", --" + f.Name
			}
			collected = append(collected, flagItem{
				s: Suggestion{
					InsertText:  "--" + f.Name,
					Label:       label,
					Tag:         "[flag]",
					Description: f.Usage,
					AddSpace:    f.NoOptDefVal == "",
				},
				local: isLocal,
				name:  f.Name,
			})
		})
	}
	collect(cmd.Flags(), true)
	collect(cmd.InheritedFlags(), false)
	sort.Slice(collected, func(i, j int) bool {
		a, b := collected[i], collected[j]
		if a.name == "as" && b.name != "as" {
			return true
		}
		if b.name == "as" && a.name != "as" {
			return false
		}
		if a.local != b.local {
			return a.local
		}
		return a.name < b.name
	})

	items := make([]Suggestion, 0, len(collected))
	for _, ci := range collected {
		items = append(items, ci.s)
	}

	hint := cmd.Use
	if cmd.Short != "" {
		hint = fmt.Sprintf("%s — %s", cmd.Use, cmd.Short)
	}
	return SuggestionResult{
		Items:       filterSuggestions(items, tok),
		ContextHint: hint,
	}
}

func (c *Completer) pipelineShorthandInputs(p gate.Pipeline, completed []string, tok ActiveToken) []Suggestion {
	used := usedPipelineInputs(completed)
	keys := sortedKeys(p.Inputs)
	raw := make([]Suggestion, 0, len(keys))
	for _, k := range keys {
		if used[k] {
			continue
		}
		raw = append(raw, Suggestion{
			InsertText:  "-i " + k + "=",
			Label:       "-i " + k + "=",
			Tag:         "[" + p.Inputs[k] + "]",
			Description: "input for " + p.Name,
			AddSpace:    false,
		})
	}
	if tok.Current == "" {
		for i := range raw {
			raw[i].ReplaceStart = tok.ReplaceStart
			raw[i].ReplaceEnd = tok.ReplaceEnd
		}
		return raw
	}
	return filterSuggestions(raw, tok)
}

func usedPipelineInputs(completed []string) map[string]bool {
	used := map[string]bool{}
	for i := 0; i < len(completed); i++ {
		if (completed[i] == "-i" || completed[i] == "--input") && i+1 < len(completed) {
			if k, _, ok := strings.Cut(completed[i+1], "="); ok {
				used[k] = true
			}
			i++
		}
	}
	return used
}

func isRepeatableFlag(f *pflag.Flag) bool {
	if f == nil || f.Value == nil {
		return false
	}
	t := f.Value.Type()
	return t == "stringArray" || t == "stringSlice"
}

func usedFlags(cmd *cobra.Command, tokens []string) map[string]bool {
	used := map[string]bool{}
	for i := 0; i < len(tokens); i++ {
		t := tokens[i]
		if !strings.HasPrefix(t, "-") || t == "-" || t == "--" {
			continue
		}
		name, _, hasEq := strings.Cut(strings.TrimLeft(t, "-"), "=")
		if f := lookupFlag(cmd, name); f != nil {
			used[f.Name] = true
			if !hasEq && f.NoOptDefVal == "" && i+1 < len(tokens) {
				i++
			}
			continue
		}
		used[name] = true
	}
	return used
}

func formatCommandPreviewHint(cmd *cobra.Command) string {
	var names []string
	seen := map[string]bool{}
	add := func(fs *pflag.FlagSet) {
		if fs == nil {
			return
		}
		fs.VisitAll(func(f *pflag.Flag) {
			if f.Hidden || f.Name == "help" || seen[f.Name] {
				return
			}
			seen[f.Name] = true
			names = append(names, "--"+f.Name)
		})
	}
	add(cmd.Flags())
	add(cmd.InheritedFlags())
	sort.Slice(names, func(i, j int) bool {
		if names[i] == "--as" && names[j] != "--as" {
			return true
		}
		if names[j] == "--as" && names[i] != "--as" {
			return false
		}
		return names[i] < names[j]
	})
	base := cmd.Name()
	if cmd.Short != "" {
		base += " — " + cmd.Short
	}
	if len(names) == 0 {
		return base
	}
	if len(names) > 4 {
		names = names[:4]
	}
	return fmt.Sprintf("%s (Space/Tab for flags: %s)", base, strings.Join(names, ", "))
}

func (c *Completer) suggestPipelines(verb string, tok ActiveToken) SuggestionResult {
	wantKind := gate.KindCommand
	if verb == "query" {
		wantKind = gate.KindQuery
	}
	items := make([]Suggestion, 0, len(c.pipelines))
	for _, p := range c.pipelines {
		if p.Kind != wantKind {
			continue
		}
		tag := fmt.Sprintf("[%s]", p.Mode)
		desc := p.Description
		if len(p.Inputs) > 0 {
			keys := sortedKeys(p.Inputs)
			if desc != "" {
				desc += "  "
			}
			desc += "inputs: " + strings.Join(keys, ", ")
		}
		items = append(items, Suggestion{
			InsertText:  p.Name,
			Label:       p.Name,
			Tag:         tag,
			Description: desc,
			AddSpace:    true,
		})
	}
	return SuggestionResult{
		Items:       filterSuggestions(items, tok),
		ContextHint: fmt.Sprintf("Select a %s pipeline (%d loaded)", wantKind, len(items)),
	}
}

func (c *Completer) suggestPipelineInputs(p gate.Pipeline, completed []string, tok ActiveToken) SuggestionResult {
	used := map[string]bool{}
	for i := 0; i < len(completed); i++ {
		if (completed[i] == "-i" || completed[i] == "--input") && i+1 < len(completed) {
			if k, _, ok := strings.Cut(completed[i+1], "="); ok {
				used[k] = true
			}
			i++
		}
	}
	keys := sortedKeys(p.Inputs)
	items := make([]Suggestion, 0, len(keys))
	for _, k := range keys {
		if used[k] {
			continue
		}
		items = append(items, Suggestion{
			InsertText:  k + "=",
			Label:       k + "=",
			Tag:         "[" + p.Inputs[k] + "]",
			Description: "input parameter for " + p.Name,
			AddSpace:    false,
		})
	}
	return SuggestionResult{
		Items:       filterSuggestions(items, tok),
		ContextHint: formatPipelineHint(p),
	}
}

func (c *Completer) suggestWorks(verb string, tok ActiveToken) SuggestionResult {
	items := make([]Suggestion, 0, len(c.works))
	for _, w := range c.works {
		if w.Status != "" && !strings.EqualFold(w.Status, "pending") {
			continue
		}
		items = append(items, Suggestion{
			InsertText:  w.ID,
			Label:       w.ID,
			Tag:         "[pending]",
			Description: w.Prompt,
			AddSpace:    true,
		})
	}
	return SuggestionResult{
		Items:       filterSuggestions(items, tok),
		ContextHint: fmt.Sprintf("Select a pending work_id to %s (%d pending)", verb, len(items)),
	}
}

func (c *Completer) findPipeline(name string) (gate.Pipeline, bool) {
	for _, p := range c.pipelines {
		if p.Name == name {
			return p, true
		}
	}
	return gate.Pipeline{}, false
}

func formatPipelineHint(p gate.Pipeline) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s [%s/%s]", p.Name, p.Kind, p.Mode)
	if p.Description != "" {
		b.WriteString(" — ")
		b.WriteString(p.Description)
	}
	if len(p.Inputs) > 0 {
		keys := sortedKeys(p.Inputs)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, fmt.Sprintf("%s:%s", k, p.Inputs[k]))
		}
		b.WriteString(" | inputs: ")
		b.WriteString(strings.Join(parts, ", "))
	}
	return b.String()
}

func filterSuggestions(all []Suggestion, tok ActiveToken) []Suggestion {
	q := strings.ToLower(tok.Current)
	var prefixMatches, containsMatches []Suggestion
	for _, s := range all {
		s.ReplaceStart = tok.ReplaceStart
		s.ReplaceEnd = tok.ReplaceEnd
		target := strings.ToLower(s.InsertText)
		label := strings.ToLower(s.Label)
		if q == "" || strings.HasPrefix(target, q) || strings.HasPrefix(label, q) {
			prefixMatches = append(prefixMatches, s)
		} else if strings.Contains(target, q) || strings.Contains(label, q) || strings.Contains(strings.ToLower(s.Description), q) {
			containsMatches = append(containsMatches, s)
		}
	}
	out := append(prefixMatches, containsMatches...)
	if len(out) > 20 {
		out = out[:20]
	}
	return out
}

func walkCobra(root *cobra.Command, tokens []string) (active *cobra.Command, posArgs []string, lastFlag string) {
	active = root
	for i := 0; i < len(tokens); i++ {
		t := tokens[i]
		if strings.HasPrefix(t, "-") {
			if strings.Contains(t, "=") {
				lastFlag = ""
				continue
			}
			// Handle boolean flags without consuming next value.
			name := strings.TrimLeft(t, "-")
			f := lookupFlag(active, name)
			if f != nil && f.NoOptDefVal != "" {
				lastFlag = ""
				continue
			}
			if i == len(tokens)-1 {
				lastFlag = t
				return active, posArgs, lastFlag
			}
			// Skip the flag's argument value.
			i++
			lastFlag = ""
			continue
		}

		// Try matching a subcommand while we haven't started positional args.
		if len(posArgs) == 0 {
			if sub := findSubcommand(active, t); sub != nil {
				active = sub
				lastFlag = ""
				continue
			}
		}
		posArgs = append(posArgs, t)
		lastFlag = ""
	}
	return active, posArgs, lastFlag
}

func findSubcommand(cmd *cobra.Command, name string) *cobra.Command {
	for _, sub := range cmd.Commands() {
		if sub.Name() == name {
			return sub
		}
		for _, alias := range sub.Aliases {
			if alias == name {
				return sub
			}
		}
	}
	return nil
}

func lookupFlag(cmd *cobra.Command, name string) *pflag.Flag {
	if cmd == nil || name == "" {
		return nil
	}
	if len(name) == 1 {
		if f := cmd.Flags().ShorthandLookup(name); f != nil {
			return f
		}
		return cmd.InheritedFlags().ShorthandLookup(name)
	}
	if f := cmd.Flags().Lookup(name); f != nil {
		return f
	}
	return cmd.InheritedFlags().Lookup(name)
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
