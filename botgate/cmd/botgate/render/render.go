package render

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/lipgloss/table"

	"github.com/SongZihuan/hbots/botgate/internal/demo"
	"github.com/SongZihuan/hbots/botgate/pkg/client/httpapi"
	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	channelsvc "github.com/SongZihuan/hbots/botgate/pkg/services/channel"
)

// ResponseMeta supplies CLI context for choosing the most readable renderer.
type ResponseMeta struct {
	Command  string // "me", "works", "inbox", "cmd", "query", "approve", "reject", "reply", "event"
	Pipeline string // e.g. "auth.me", "work.list", "inbox.list", "pipeline.list", "send-notice"
	Actor    string // e.g. "bot", "human", ""
}

// Adaptive palette shared across TUI and pretty CLI output.
var (
	ColorAccent  = lipgloss.AdaptiveColor{Light: "#4338CA", Dark: "#818CF8"}
	ColorSuccess = lipgloss.AdaptiveColor{Light: "#047857", Dark: "#34D399"}
	ColorWarn    = lipgloss.AdaptiveColor{Light: "#B45309", Dark: "#FBBF24"}
	ColorDanger  = lipgloss.AdaptiveColor{Light: "#B91C1C", Dark: "#F87171"}
	ColorInfo    = lipgloss.AdaptiveColor{Light: "#0369A1", Dark: "#38BDF8"}
	ColorMuted   = lipgloss.AdaptiveColor{Light: "#6B7280", Dark: "#9CA3AF"}
	ColorBorder  = lipgloss.AdaptiveColor{Light: "#D1D5DB", Dark: "#374151"}
	ColorText    = lipgloss.AdaptiveColor{Light: "#111827", Dark: "#F3F4F6"}
	ColorSubtle  = lipgloss.AdaptiveColor{Light: "#F3F4F6", Dark: "#1F2937"}
)

var (
	cardStyle = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(ColorBorder).
			Padding(0, 1)

	errCardStyle = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(ColorDanger).
			Padding(0, 1)

	asyncCardStyle = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(ColorInfo).
			Padding(0, 1)

	sseCardStyle = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(ColorAccent).
			Padding(0, 1)

	titleStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(ColorAccent)

	errTitleStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(ColorDanger)

	keyStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(ColorMuted)

	valStyle = lipgloss.NewStyle().
			Foreground(ColorText)

	mutedStyle = lipgloss.NewStyle().
			Foreground(ColorMuted)

	hintStyle = lipgloss.NewStyle().
			Foreground(ColorMuted).
			Italic(true)

	badgeBase = lipgloss.NewStyle().
			Padding(0, 1).
			Bold(true)
)

// StatusBadge renders a compact colored pill for pipeline run or work status.
func StatusBadge(status string) string {
	s := strings.ToLower(strings.TrimSpace(status))
	switch s {
	case "completed", "ok", "running", "replied", "approved", "approve":
		fg := ColorSuccess
		if s == "running" {
			fg = ColorInfo
		}
		return badgeBase.Foreground(fg).Render("● " + s)
	case "pending", "waiting", "starting":
		return badgeBase.Foreground(ColorWarn).Render("◐ " + s)
	case "cancelled", "canceled", "rejected", "reject", "timed_out", "stopped":
		return badgeBase.Foreground(ColorMuted).Render("○ " + s)
	case "failed", "error":
		return badgeBase.Foreground(ColorDanger).Render("✖ " + s)
	default:
		if s == "" {
			s = "unknown"
		}
		return badgeBase.Foreground(ColorInfo).Render(s)
	}
}

// ModeBadge renders a compact tag for pipeline kind/mode pairs.
func ModeBadge(kind, mode string) string {
	label := strings.TrimSpace(kind)
	if m := strings.TrimSpace(mode); m != "" {
		label += "/" + m
	}
	color := ColorInfo
	if strings.EqualFold(kind, "command") && strings.EqualFold(mode, "async") {
		color = ColorWarn
	} else if strings.EqualFold(kind, "command") {
		color = ColorAccent
	}
	return lipgloss.NewStyle().Foreground(color).Bold(true).Render("[" + label + "]")
}

// RenderResponse formats an HTTP API response (or error) into a human-friendly Lip Gloss view.
func RenderResponse(meta ResponseMeta, resp *httpapi.Response, err error, width int) string {
	maxW := clampWidth(width, 44, 120)
	if err != nil {
		return renderError(meta, resp, err, maxW)
	}
	if resp == nil {
		return cardStyle.Width(maxW).Render(mutedStyle.Render("(empty response)"))
	}

	var execRes gate.ExecuteResult
	if json.Unmarshal(resp.Body, &execRes) == nil && (execRes.Status != "" || execRes.Output != nil || execRes.RunID != "") {
		// Async accepted / in-flight run card.
		if resp.StatusCode == 202 ||
			(execRes.RunID != "" && (execRes.Status == gate.RunPending || execRes.Status == gate.RunRunning || execRes.Status == gate.RunWaiting)) {
			return renderAsyncAccepted(meta, execRes, maxW)
		}

		pipeline := meta.Pipeline
		switch {
		case pipeline == "auth.me" || meta.Command == "me":
			if idMap, ok := execRes.Output["identity"].(map[string]any); ok {
				return renderIdentity(meta, execRes, idMap, maxW)
			}
		case pipeline == "work.list" || meta.Command == "works":
			if rawWorks, ok := execRes.Output["works"].([]any); ok {
				return renderWorks(meta, execRes, rawWorks, maxW)
			}
		case pipeline == "inbox.list" || meta.Command == "inbox":
			if rawMsgs, ok := execRes.Output["messages"].([]any); ok {
				return renderInbox(meta, execRes, rawMsgs, maxW)
			}
		case pipeline == "pipeline.list":
			if rawPipes, ok := execRes.Output["pipelines"].([]any); ok {
				return renderPipelines(meta, execRes, rawPipes, maxW)
			}
		}

		return renderGenericResult(meta, execRes, maxW)
	}

	// Fallback: generic JSON object (e.g. webhook gateway response).
	var obj map[string]any
	if json.Unmarshal(resp.Body, &obj) == nil {
		header := formatHeader(meta, fmt.Sprintf("HTTP %d", resp.StatusCode))
		lines := []string{header}
		lines = append(lines, formatKVLines(obj, maxW-4)...)
		return cardStyle.MaxWidth(maxW).Render(strings.Join(lines, "\n"))
	}

	return cardStyle.MaxWidth(maxW).Render(
		formatHeader(meta, fmt.Sprintf("HTTP %d", resp.StatusCode)) + "\n" + strings.TrimSpace(string(resp.Body)),
	)
}

func renderError(meta ResponseMeta, resp *httpapi.Response, err error, maxW int) string {
	header := errTitleStyle.Render("✖ Error")
	if label := metaLabel(meta); label != "" {
		header += " " + mutedStyle.Render("· "+label)
	}
	if resp != nil && resp.StatusCode > 0 {
		header += " " + mutedStyle.Render(fmt.Sprintf("(HTTP %d)", resp.StatusCode))
	}

	detail := err.Error()
	if resp != nil && len(resp.Body) > 0 {
		var bodyErr struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(resp.Body, &bodyErr) == nil && bodyErr.Error != "" {
			detail = bodyErr.Error
		} else {
			raw := strings.TrimSpace(string(resp.Body))
			if raw != "" {
				detail = detail + "\n" + raw
			}
		}
	}

	return errCardStyle.MaxWidth(maxW).Render(header + "\n" + valStyle.Render(detail))
}

func renderAsyncAccepted(meta ResponseMeta, res gate.ExecuteResult, maxW int) string {
	header := titleStyle.Render("⏳ Async Run Accepted")
	if meta.Pipeline != "" {
		header += " " + valStyle.Bold(true).Render(meta.Pipeline)
	}
	lines := []string{
		header,
		fmt.Sprintf("%s %s", keyStyle.Render("Status :"), StatusBadge(string(res.Status))),
		fmt.Sprintf("%s %s", keyStyle.Render("Run ID :"), valStyle.Bold(true).Render(res.RunID)),
	}
	if meta.Actor != "" {
		lines = append(lines, fmt.Sprintf("%s %s", keyStyle.Render("Actor  :"), valStyle.Render(meta.Actor)))
	}
	if len(res.Output) > 0 {
		lines = append(lines, formatKVLines(res.Output, maxW-4)...)
	}
	lines = append(lines, hintStyle.Render("Tip: run `demo client works --as human` or `demo client inbox --as bot` to track progress."))
	return asyncCardStyle.MaxWidth(maxW).Render(strings.Join(lines, "\n"))
}

func renderIdentity(meta ResponseMeta, res gate.ExecuteResult, id map[string]any, maxW int) string {
	header := formatHeader(meta, string(res.Status))
	roles := formatRoles(id["roles"])
	lines := []string{
		header,
		fmt.Sprintf("%s %s", keyStyle.Render("ID      :"), valStyle.Bold(true).Render(strField(id, "id"))),
		fmt.Sprintf("%s %s", keyStyle.Render("Name    :"), valStyle.Render(strField(id, "name"))),
		fmt.Sprintf("%s %s", keyStyle.Render("Source  :"), valStyle.Render(strField(id, "source"))),
		fmt.Sprintf("%s %s", keyStyle.Render("Roles   :"), roles),
		fmt.Sprintf("%s %s", keyStyle.Render("Channel :"), valStyle.Render(strField(id, "channel_type"))),
	}
	return cardStyle.MaxWidth(maxW).Render(strings.Join(lines, "\n"))
}

func renderWorks(meta ResponseMeta, res gate.ExecuteResult, rawWorks []any, maxW int) string {
	header := formatHeader(meta, string(res.Status))
	if len(rawWorks) == 0 {
		return cardStyle.MaxWidth(maxW).Render(header + "\n" + mutedStyle.Render("No pending work items."))
	}

	rows := make([][]string, 0, len(rawWorks))
	for _, item := range rawWorks {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		rows = append(rows, []string{
			strField(m, "id"),
			strField(m, "status"),
			strField(m, "assignee"),
			truncate(strField(m, "prompt"), 44),
			shortTime(strField(m, "created_at")),
		})
	}
	t := styledTable([]string{"Work ID", "Status", "Assignee", "Prompt", "Created"}, rows, maxW-4)
	return cardStyle.MaxWidth(maxW).Render(header + "\n" + t.Render())
}

func renderInbox(meta ResponseMeta, res gate.ExecuteResult, rawMsgs []any, maxW int) string {
	header := formatHeader(meta, string(res.Status))
	if len(rawMsgs) == 0 {
		return cardStyle.MaxWidth(maxW).Render(header + "\n" + mutedStyle.Render("Inbox is empty."))
	}

	rows := make([][]string, 0, len(rawMsgs))
	for _, item := range rawMsgs {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		rows = append(rows, []string{
			shortTime(strField(m, "created_at")),
			strField(m, "kind"),
			truncate(strField(m, "id"), 20),
			truncate(compactPayload(m["payload"]), 48),
		})
	}
	t := styledTable([]string{"Time", "Kind", "Message ID", "Payload"}, rows, maxW-4)
	return cardStyle.MaxWidth(maxW).Render(header + "\n" + t.Render())
}

func renderPipelines(meta ResponseMeta, res gate.ExecuteResult, rawPipes []any, maxW int) string {
	header := formatHeader(meta, string(res.Status))
	if len(rawPipes) == 0 {
		return cardStyle.MaxWidth(maxW).Render(header + "\n" + mutedStyle.Render("No pipelines loaded."))
	}

	rows := make([][]string, 0, len(rawPipes))
	for _, item := range rawPipes {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		kindMode := strField(m, "kind")
		if mode := strField(m, "mode"); mode != "" {
			kindMode += "/" + mode
		}
		rows = append(rows, []string{
			strField(m, "name"),
			kindMode,
			formatInputs(m["inputs"]),
			truncate(strField(m, "description"), 40),
		})
	}
	t := styledTable([]string{"Pipeline", "Kind/Mode", "Inputs", "Description"}, rows, maxW-4)
	return cardStyle.MaxWidth(maxW).Render(header + "\n" + t.Render())
}

func renderGenericResult(meta ResponseMeta, res gate.ExecuteResult, maxW int) string {
	header := formatHeader(meta, string(res.Status))
	lines := []string{header}
	if res.RunID != "" {
		lines = append(lines, fmt.Sprintf("%s %s", keyStyle.Render("Run ID :"), valStyle.Render(res.RunID)))
	}
	if len(res.Output) > 0 {
		lines = append(lines, formatKVLines(res.Output, maxW-4)...)
	} else {
		lines = append(lines, mutedStyle.Render("(no output)"))
	}
	return cardStyle.MaxWidth(maxW).Render(strings.Join(lines, "\n"))
}

// RenderInitSummary renders the workspace summary produced by `demo.Init`.
func RenderInitSummary(summary demo.InitSummary, width int) string {
	maxW := clampWidth(width, 48, 110)
	lines := []string{
		titleStyle.Render("✓ Demo Workspace Initialized"),
		fmt.Sprintf("%s %s", keyStyle.Render("Workspace :"), valStyle.Render(summary.Layout.Dir)),
		fmt.Sprintf("%s %s", keyStyle.Render("Config    :"), valStyle.Render(summary.Layout.ConfigPath)),
		fmt.Sprintf("%s %s", keyStyle.Render("Core DB   :"), valStyle.Render(summary.DBPath)),
	}
	if summary.AuthDBPath != "" {
		lines = append(lines, fmt.Sprintf("%s %s", keyStyle.Render("Auth DB   :"), valStyle.Render(summary.AuthDBPath)))
	}
	lines = append(lines, fmt.Sprintf("%s %s (%d newly written)", keyStyle.Render("Pipelines :"), valStyle.Render(summary.PipelinesDir), summary.PipelinesWritten))
	lines = append(lines, "")

	rows := [][]string{
		{"bot", demo.DemoBotID, demo.DemoBotToken, "bot, sales"},
		{"human", demo.DemoHumanID, demo.DemoHumanToken, "human, ops-approver"},
		{"webhook", demo.DemoWebhookID, demo.DemoWebhookToken, "system, webhook"},
	}
	t := styledTable([]string{"Alias", "ID", "Token", "Roles"}, rows, maxW-4)
	lines = append(lines, keyStyle.Render("Seeded Identities:"))
	lines = append(lines, t.Render())
	lines = append(lines, hintStyle.Render("Next: run `demo server run` to start core (:8080) and gateway (:8081)."))
	return cardStyle.MaxWidth(maxW).Render(strings.Join(lines, "\n"))
}

// RenderSSEEvent renders a live SSE push event card for the TUI timeline.
func RenderSSEEvent(actor string, ev channelsvc.SSEEvent, width int) string {
	maxW := clampWidth(width, 44, 116)
	who := actor
	if who == "" {
		who = "sse"
	}
	header := titleStyle.Render(fmt.Sprintf("⚡ SSE · %s", who)) + " " + badgeBase.Foreground(ColorInfo).Render(ev.Event)
	if ev.ID != "" {
		header += " " + mutedStyle.Render("id="+ev.ID)
	}
	body := strings.TrimSpace(ev.Data)
	if body != "" {
		var parsed map[string]any
		if json.Unmarshal([]byte(body), &parsed) == nil {
			body = compactPayload(parsed)
		}
	}
	content := header
	if body != "" {
		content += "\n" + valStyle.Render(truncate(body, maxW-6))
	}
	return sseCardStyle.MaxWidth(maxW).Render(content)
}

// ExtractDynamicVars pulls useful session variables (run_id, work_id) from API responses
// so Guide steps can interpolate {{run_id}} and {{work_id}} automatically.
func ExtractDynamicVars(meta ResponseMeta, resp *httpapi.Response) map[string]string {
	if resp == nil || len(resp.Body) == 0 {
		return nil
	}
	var res gate.ExecuteResult
	if err := json.Unmarshal(resp.Body, &res); err != nil {
		return nil
	}
	vars := map[string]string{}
	if res.RunID != "" {
		vars["run_id"] = res.RunID
	}
	if res.Output != nil {
		if wid, ok := res.Output["work_id"].(string); ok && wid != "" {
			vars["work_id"] = wid
		}
		if rawWorks, ok := res.Output["works"].([]any); ok {
			for _, item := range rawWorks {
				m, ok := item.(map[string]any)
				if !ok {
					continue
				}
				id := strField(m, "id")
				status := strings.ToLower(strField(m, "status"))
				if id != "" && status == "pending" {
					vars["work_id"] = id
					break
				}
			}
			if _, has := vars["work_id"]; !has && len(rawWorks) > 0 {
				if m, ok := rawWorks[0].(map[string]any); ok {
					if id := strField(m, "id"); id != "" {
						vars["work_id"] = id
					}
				}
			}
		}
	}
	if meta.Pipeline == "work.reply" && vars["work_id"] == "" {
		// No-op when reply doesn't return work_id.
		delete(vars, "work_id")
	}
	if len(vars) == 0 {
		return nil
	}
	return vars
}

func formatHeader(meta ResponseMeta, status string) string {
	parts := []string{}
	if label := metaLabel(meta); label != "" {
		parts = append(parts, titleStyle.Render(label))
	}
	if status != "" {
		parts = append(parts, StatusBadge(status))
	}
	if meta.Actor != "" {
		parts = append(parts, mutedStyle.Render("as "+meta.Actor))
	}
	if len(parts) == 0 {
		return titleStyle.Render("Response")
	}
	return strings.Join(parts, "  ")
}

func metaLabel(meta ResponseMeta) string {
	switch {
	case meta.Pipeline != "" && meta.Command != "" && meta.Command != meta.Pipeline:
		return meta.Command + " · " + meta.Pipeline
	case meta.Pipeline != "":
		return meta.Pipeline
	default:
		return meta.Command
	}
}

func styledTable(headers []string, rows [][]string, width int) *table.Table {
	t := table.New().
		Border(lipgloss.NormalBorder()).
		BorderStyle(lipgloss.NewStyle().Foreground(ColorBorder)).
		Headers(headers...).
		Rows(rows...).
		StyleFunc(func(row, _ int) lipgloss.Style {
			if row == table.HeaderRow {
				return lipgloss.NewStyle().Bold(true).Foreground(ColorAccent).Padding(0, 1)
			}
			return lipgloss.NewStyle().Foreground(ColorText).Padding(0, 1)
		})
	if width > 20 {
		t = t.Width(width)
	}
	return t
}

func formatKVLines(m map[string]any, maxW int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	lines := make([]string, 0, len(keys))
	for _, k := range keys {
		lines = append(lines, fmt.Sprintf("%s %s", keyStyle.Render(k+":"), valStyle.Render(truncate(formatAny(m[k]), maxW))))
	}
	return lines
}

func formatAny(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case string:
		return x
	case bool, float64, int, int64:
		return fmt.Sprint(x)
	default:
		b, err := json.Marshal(x)
		if err != nil {
			return fmt.Sprint(x)
		}
		return string(b)
	}
}

func formatRoles(v any) string {
	list, ok := v.([]any)
	if !ok || len(list) == 0 {
		return mutedStyle.Render("(none)")
	}
	badges := make([]string, 0, len(list))
	for _, item := range list {
		badges = append(badges, lipgloss.NewStyle().
			Background(ColorSubtle).
			Foreground(ColorAccent).
			Padding(0, 1).
			Render(fmt.Sprint(item)))
	}
	return strings.Join(badges, " ")
}

func formatInputs(v any) string {
	m, ok := v.(map[string]any)
	if !ok || len(m) == 0 {
		return "-"
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return strings.Join(keys, ", ")
}

func compactPayload(v any) string {
	if v == nil {
		return "{}"
	}
	if m, ok := v.(map[string]any); ok {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, fmt.Sprintf("%s=%s", k, formatAny(m[k])))
		}
		return strings.Join(parts, " ")
	}
	return formatAny(v)
}

func strField(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

func shortTime(raw string) string {
	if raw == "" {
		return "-"
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.Local().Format("15:04:05")
		}
	}
	return truncate(raw, 19)
}

func truncate(s string, max int) string {
	if max <= 3 {
		return s
	}
	r := []rune(strings.ReplaceAll(s, "\n", " "))
	if len(r) <= max {
		return string(r)
	}
	return string(r[:max-1]) + "…"
}

func clampWidth(width, minW, maxW int) int {
	if width <= 0 {
		return 88
	}
	w := width - 2
	if w < minW {
		return minW
	}
	if w > maxW {
		return maxW
	}
	return w
}
