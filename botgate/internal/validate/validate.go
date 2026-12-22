// Package validate is a read-only static checker for *.star pipelines.
// Callers load configuration themselves and pass the resolved pipelines directory
// plus the enabled plugin set. This package does not read config files or environment variables.
package validate

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"go.starlark.net/syntax"

	"github.com/SongZihuan/hbots/botgate/internal/internal/pipeline"
	"github.com/SongZihuan/hbots/botgate/pkg/gate"
)

// Severity classifies a diagnostic. Only error-level issues fail validation.
type Severity string

const (
	SeverityError   Severity = "error"
	SeverityWarning Severity = "warning"
)

// Issue is one structured static-check finding.
type Issue struct {
	Severity Severity `json:"severity"`
	Code     string   `json:"code"`
	File     string   `json:"file,omitempty"`
	Line     int      `json:"line,omitempty"`
	Message  string   `json:"message"`
}

func (i Issue) String() string {
	loc := i.File
	if i.Line > 0 {
		loc = fmt.Sprintf("%s:%d", i.File, i.Line)
	}
	if loc == "" {
		return fmt.Sprintf("%s [%s] %s", i.Severity, i.Code, i.Message)
	}
	return fmt.Sprintf("%s [%s] %s: %s", i.Severity, i.Code, loc, i.Message)
}

// Report is the aggregated result of a read-only validation run.
type Report struct {
	Issues []Issue `json:"issues,omitempty"`
}

// Failed reports whether any error-level issue was recorded.
func (r Report) Failed() bool {
	for _, issue := range r.Issues {
		if issue.Severity != SeverityWarning {
			return true
		}
	}
	return false
}

// Error returns a combined diagnostic, or nil when the report is clean.
func (r Report) Error() error {
	if !r.Failed() {
		return nil
	}
	lines := []string{fmt.Sprintf("校验失败，共 %d 项：", len(r.Issues))}
	for _, issue := range r.Issues {
		lines = append(lines, "- "+issue.String())
	}
	return fmt.Errorf("%s", strings.Join(lines, "\n"))
}

func (r *Report) errorf(code, file string, line int, format string, args ...any) {
	r.Issues = append(r.Issues, Issue{Severity: SeverityError, Code: code, File: file, Line: line, Message: fmt.Sprintf(format, args...)})
}

// Script is the read-only view of one parsed *.star pipeline.
type Script struct {
	Path     string
	Source   string
	File     *syntax.File
	Pipeline *gate.Pipeline
}

// Rule is a pluggable static check. AuthGuardRule is enabled by default.
type Rule interface {
	Code() string
	Check(script Script) []Issue
}

// DefaultRules returns the static checks that Check always runs.
func DefaultRules() []Rule {
	return []Rule{AuthGuardRule{}}
}

// PluginSpec is the enablement envelope used by static checks.
type PluginSpec struct {
	Enabled *bool
}

// Options configures Check. PipelinesDir must already be resolved by the caller.
type Options struct {
	PipelinesDir string
	Plugins      map[string]PluginSpec
	Rules        []Rule
}

var builtinSteps = map[string][]string{
	"auth":       {"auth.verify", "auth.me", "auth.update"},
	"channel":    {"channel.send", "inbox.list"},
	"cron":       {"cron.create", "cron.list", "cron.delete"},
	"env":        {},
	"http":       {"http.request", "http.get", "http.post", "http.put", "http.delete"},
	"kv":         {"kv.get", "kv.set", "kv.delete"},
	"notify":     {"notify.send", "notify.verify", "notify.pull"},
	"githubflow": {"githubflow.accept", "githubflow.lock", "githubflow.approve", "githubflow.reject", "githubflow.get", "githubflow.pr", "githubflow.ci", "githubflow.snapshot", "githubflow.checks", "githubflow.verify_ready", "githubflow.execute", "githubflow.release", "githubflow.settle"},
	"work":       {"work.create", "work.list", "work.reply"},
}

// Check statically validates pipeline scripts in PipelinesDir against enabled plugin steps.
func Check(opts Options) Report {
	var report Report
	pipeDir := strings.TrimSpace(opts.PipelinesDir)
	if pipeDir == "" {
		report.errorf("config.required", "", 0, "缺少必填项 engine.pipelines_dir")
		return report
	}
	steps := stepSet(opts.Plugins, &report, pipeDir)
	rules := append(DefaultRules(), opts.Rules...)
	checkPipelines(&report, pipeDir, steps, rules)
	return report
}

func stepSet(specs map[string]PluginSpec, report *Report, file string) map[string]struct{} {
	out := map[string]struct{}{"log": {}, "sys.list_pipelines": {}, "sys.emit_event": {}}
	var unknown []string
	for name := range specs {
		if _, ok := builtinSteps[name]; !ok {
			unknown = append(unknown, name)
		}
	}
	sort.Strings(unknown)
	for _, name := range unknown {
		report.errorf("plugin.unknown", file, 0, "配置中存在未知插件 %q", name)
	}
	for name, steps := range builtinSteps {
		if spec, ok := specs[name]; ok && spec.Enabled != nil && !*spec.Enabled {
			continue
		}
		for _, step := range steps {
			out[step] = struct{}{}
		}
	}
	return out
}

func checkPipelines(report *Report, dir string, steps map[string]struct{}, rules []Rule) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		report.errorf("path.unreadable", dir, 0, "流水线目录不存在或不可读")
		return
	}
	var files []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.ToLower(filepath.Ext(entry.Name())) == ".star" {
			files = append(files, entry.Name())
		}
	}
	sort.Strings(files)
	seen := map[string]string{}
	for _, name := range files {
		path := filepath.Join(dir, name)
		src, err := os.ReadFile(path)
		if err != nil {
			report.errorf("path.unreadable", path, 0, "脚本不可读: %v", err)
			continue
		}
		file, err := (&syntax.FileOptions{}).Parse(path, string(src), syntax.RetainComments)
		if err != nil {
			report.errorf("star.syntax", path, lineOf(err), "%v", err)
			continue
		}
		parsed, err := pipeline.ParseStarlark(path, string(src))
		if err != nil {
			report.errorf("star.pipeline", path, lineOf(err), "%v", err)
			continue
		}
		if prev, dup := seen[parsed.Name]; dup {
			report.errorf("star.duplicate", path, 0, "流水线名称 %q 与 %s 重复", parsed.Name, prev)
		} else {
			seen[parsed.Name] = name
		}
		script := Script{Path: path, Source: string(src), File: file, Pipeline: parsed}
		for _, step := range collectSteps(file) {
			if _, ok := steps[step.name]; !ok {
				report.errorf("star.step", path, step.line, "引用了未注册的 step %q", step.name)
			}
		}
		for _, rule := range rules {
			if rule != nil {
				report.Issues = append(report.Issues, rule.Check(script)...)
			}
		}
	}
}

type stepRef struct {
	name string
	line int
}

func collectSteps(file *syntax.File) []stepRef {
	var out []stepRef
	syntax.Walk(file, func(node syntax.Node) bool {
		if call, ok := node.(*syntax.CallExpr); ok {
			if name, line := stepFromCall(call); name != "" {
				out = append(out, stepRef{name: name, line: line})
			}
		}
		return true
	})
	return out
}

func stepFromCall(call *syntax.CallExpr) (string, int) {
	dot, ok := call.Fn.(*syntax.DotExpr)
	if !ok || dot.Name == nil {
		return "", 0
	}
	line := int(dot.Name.NamePos.Line)
	if inner, ok := dot.X.(*syntax.DotExpr); ok && inner.Name != nil {
		if ident, ok := inner.X.(*syntax.Ident); ok && ident.Name == "env" {
			return inner.Name.Name + "." + dot.Name.Name, line
		}
	}
	if ident, ok := dot.X.(*syntax.Ident); ok && ident.Name == "env" && dot.Name.Name == "call" && len(call.Args) > 0 {
		if lit, ok := call.Args[0].(*syntax.Literal); ok && lit.Token == syntax.STRING {
			s, _ := lit.Value.(string)
			return s, line
		}
	}
	return "", 0
}

func lineOf(err error) int {
	if err == nil {
		return 0
	}
	for _, part := range strings.Split(err.Error(), ":") {
		if n, convErr := strconv.Atoi(strings.TrimSpace(part)); convErr == nil && n > 0 {
			return n
		}
	}
	return 0
}
