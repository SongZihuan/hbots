// Package validate is a read-only static checker for config.yaml and *.star pipelines.
package validate

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"go.starlark.net/syntax"

	"github.com/SongZihuan/hbots/botgate/internal/config"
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

// Options configures Check. Path may be a config file or a directory containing config.yaml.
type Options struct {
	Path  string
	Rules []Rule
}

type pluginSpec struct {
	Enabled *bool `koanf:"enabled"`
}

type fileConfig struct {
	Engine struct {
		DBPath          string `koanf:"db_path"`
		WorkflowsDBPath string `koanf:"workflows_db_path"`
		PipelinesDir    string `koanf:"pipelines_dir"`
	} `koanf:"engine"`
	Plugins map[string]pluginSpec `koanf:"plugins"`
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

// Check loads config.yaml and statically validates referenced pipeline scripts.
func Check(opts Options) Report {
	var report Report
	configPath, baseDir, ok := resolveConfigPath(opts.Path, &report)
	if !ok {
		return report
	}
	cfg, err := config.Load(fileConfig{}, config.WithFile(configPath), config.WithEnvPrefix(""))
	if err != nil {
		report.errorf("config.invalid", configPath, 0, "config.yaml 结构不合法: %v", err)
		return report
	}
	for _, field := range [][2]string{{"engine.db_path", cfg.Engine.DBPath}, {"engine.workflows_db_path", cfg.Engine.WorkflowsDBPath}, {"engine.pipelines_dir", cfg.Engine.PipelinesDir}} {
		if strings.TrimSpace(field[1]) == "" {
			report.errorf("config.required", configPath, 0, "缺少必填项 %s", field[0])
		}
	}
	steps := stepSet(cfg.Plugins, &report, configPath)
	if strings.TrimSpace(cfg.Engine.PipelinesDir) == "" {
		return report
	}
	pipeDir := cfg.Engine.PipelinesDir
	if !filepath.IsAbs(pipeDir) {
		pipeDir = filepath.Join(baseDir, pipeDir)
	}
	rules := append(DefaultRules(), opts.Rules...)
	checkPipelines(&report, pipeDir, steps, rules)
	return report
}

func resolveConfigPath(path string, report *Report) (string, string, bool) {
	path = strings.TrimSpace(path)
	if path == "" {
		report.errorf("config.missing", "", 0, "未指定 config.yaml 路径")
		return "", "", false
	}
	info, err := os.Stat(path)
	if err != nil {
		report.errorf("config.missing", path, 0, "无法读取配置路径: %v", err)
		return "", "", false
	}
	if info.IsDir() {
		cfg := filepath.Join(path, "config.yaml")
		if _, err := os.Stat(cfg); err != nil {
			report.errorf("config.missing", cfg, 0, "缺少 config.yaml")
			return "", "", false
		}
		return cfg, path, true
	}
	return path, filepath.Dir(path), true
}

func stepSet(specs map[string]pluginSpec, report *Report, file string) map[string]struct{} {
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
