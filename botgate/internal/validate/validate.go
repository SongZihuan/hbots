package validate

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"go.starlark.net/syntax"

	"github.com/SongZihuan/hbots/botgate/internal/pluginhost"
)

const (
	// AllowUnauthenticatedComment is the explicit exemption marker for public pipelines.
	AllowUnauthenticatedComment = "# botgate:allow-unauthenticated"
	authVerifyStep              = "auth.verify"
)

// Options configures offline validation of config-derived pipeline and plugin settings.
type Options struct {
	PipelinesDir string
	Plugins      map[string]pluginhost.Spec
}

// Issue is a single validation finding.
type Issue struct {
	File     string
	Pipeline string
	Message  string
}

func (i Issue) String() string {
	switch {
	case i.Pipeline != "" && i.File != "":
		return fmt.Sprintf("流水线 %q（%s）：%s", i.Pipeline, i.File, i.Message)
	case i.File != "":
		return fmt.Sprintf("%s：%s", i.File, i.Message)
	default:
		return i.Message
	}
}

// Report is the aggregated result of offline validation.
type Report struct {
	Issues []Issue
}

// OK reports whether validation found no issues.
func (r Report) OK() bool { return len(r.Issues) == 0 }

// Error returns a combined Chinese error, or nil when the report is clean.
func (r Report) Error() error {
	if r.OK() {
		return nil
	}
	lines := make([]string, 0, len(r.Issues)+1)
	lines = append(lines, fmt.Sprintf("校验失败，共 %d 项：", len(r.Issues)))
	for _, issue := range r.Issues {
		lines = append(lines, "- "+issue.String())
	}
	return fmt.Errorf("%s", strings.Join(lines, "\n"))
}

// Check statically validates *.star pipelines against enabled plugin steps and the
// default authentication guard. It never starts the engine or mutates runtime state.
func Check(opts Options) Report {
	var report Report
	steps, err := pluginhost.EnabledSteps(opts.Plugins)
	if err != nil {
		report.Issues = append(report.Issues, Issue{Message: err.Error()})
		return report
	}

	dir := strings.TrimSpace(opts.PipelinesDir)
	if dir == "" {
		report.Issues = append(report.Issues, Issue{Message: "未配置 engine.pipelines_dir"})
		return report
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			report.Issues = append(report.Issues, Issue{File: dir, Message: "流水线目录不存在"})
			return report
		}
		report.Issues = append(report.Issues, Issue{File: dir, Message: "无法读取流水线目录: " + err.Error()})
		return report
	}

	seen := map[string]string{}
	files := make([]string, 0)
	for _, entry := range entries {
		if entry.IsDir() || strings.ToLower(filepath.Ext(entry.Name())) != ".star" {
			continue
		}
		files = append(files, entry.Name())
	}
	sort.Strings(files)
	if len(files) == 0 {
		report.Issues = append(report.Issues, Issue{File: dir, Message: "未找到任何 *.star 流水线"})
		return report
	}

	for _, name := range files {
		path := filepath.Join(dir, name)
		src, err := os.ReadFile(path)
		if err != nil {
			report.Issues = append(report.Issues, Issue{File: name, Message: "无法读取文件: " + err.Error()})
			continue
		}
		issues, pipelineName := checkSource(name, string(src), steps)
		report.Issues = append(report.Issues, issues...)
		if pipelineName == "" {
			continue
		}
		if prev, ok := seen[pipelineName]; ok {
			report.Issues = append(report.Issues, Issue{
				File:     name,
				Pipeline: pipelineName,
				Message:  fmt.Sprintf("流水线名称与 %s 重复", prev),
			})
			continue
		}
		seen[pipelineName] = name
	}
	return report
}

func checkSource(fileName, source string, steps map[string]struct{}) ([]Issue, string) {
	var issues []Issue
	file, err := (&syntax.FileOptions{}).Parse(fileName, source, 0)
	if err != nil {
		return []Issue{{File: fileName, Message: "Starlark 语法错误: " + err.Error()}}, ""
	}

	meta, err := extractPipelineMeta(file)
	if err != nil {
		return []Issue{{File: fileName, Message: err.Error()}}, ""
	}
	if err := validateMeta(meta); err != nil {
		issues = append(issues, Issue{File: fileName, Pipeline: meta.Name, Message: err.Error()})
	}

	stages, err := extractStages(file)
	if err != nil {
		issues = append(issues, Issue{File: fileName, Pipeline: meta.Name, Message: err.Error()})
		return issues, meta.Name
	}
	if meta.Kind == "query" && len(stages) != 2 {
		issues = append(issues, Issue{
			File:     fileName,
			Pipeline: meta.Name,
			Message:  fmt.Sprintf("query 流水线必须恰好包含一对 guard* -> run*（当前 %d 个阶段）", len(stages)),
		})
	}

	exempt := strings.Contains(source, AllowUnauthenticatedComment)
	defs := topLevelDefs(file)
	for _, stage := range stages {
		def := defs[stage.Name]
		if def == nil {
			issues = append(issues, Issue{File: fileName, Pipeline: meta.Name, Message: fmt.Sprintf("缺少阶段函数 %q", stage.Name)})
			continue
		}
		called := collectSteps(def)
		for _, step := range called {
			if _, ok := steps[step]; !ok {
				issues = append(issues, Issue{
					File:     fileName,
					Pipeline: meta.Name,
					Message:  fmt.Sprintf("阶段 %s 引用了未启用或不存在的 step %q", stage.Name, step),
				})
			}
		}
		if stage.Kind == "guard" && !exempt && !containsStep(called, authVerifyStep) {
			issues = append(issues, Issue{
				File:     fileName,
				Pipeline: meta.Name,
				Message:  fmt.Sprintf("guard 阶段 %s 缺少 env.auth.verify；若确需公开访问，请在文件中添加注释 %s", stage.Name, AllowUnauthenticatedComment),
			})
		}
	}

	for name, def := range defs {
		if strings.HasPrefix(name, "helper_") {
			for _, step := range collectSteps(def) {
				if _, ok := steps[step]; !ok {
					issues = append(issues, Issue{
						File:     fileName,
						Pipeline: meta.Name,
						Message:  fmt.Sprintf("辅助函数 %s 引用了未启用或不存在的 step %q", name, step),
					})
				}
			}
		}
	}
	return issues, meta.Name
}

type pipelineMeta struct {
	Name string
	Kind string
	Mode string
}

func extractPipelineMeta(file *syntax.File) (pipelineMeta, error) {
	var found *syntax.CallExpr
	for _, stmt := range file.Stmts {
		exprStmt, ok := stmt.(*syntax.ExprStmt)
		if !ok {
			continue
		}
		call, ok := exprStmt.X.(*syntax.CallExpr)
		if !ok {
			continue
		}
		ident, ok := call.Fn.(*syntax.Ident)
		if !ok || ident.Name != "pipeline" {
			continue
		}
		if found != nil {
			return pipelineMeta{}, fmt.Errorf("只能声明一次 pipeline(...)")
		}
		found = call
	}
	if found == nil {
		return pipelineMeta{}, fmt.Errorf("缺少顶层 pipeline(...) 声明")
	}

	kwargs := callKeywords(found)
	meta := pipelineMeta{
		Name: stringLiteral(kwargs["name"]),
		Kind: stringLiteral(kwargs["kind"]),
		Mode: stringLiteral(kwargs["mode"]),
	}
	if meta.Name == "" {
		return pipelineMeta{}, fmt.Errorf("pipeline.name 不能为空")
	}
	if meta.Kind == "query" && meta.Mode == "" {
		meta.Mode = "sync"
	}
	return meta, nil
}

func validateMeta(meta pipelineMeta) error {
	switch meta.Kind {
	case "query":
		if meta.Mode != "sync" {
			return fmt.Errorf("query 流水线必须使用 mode=\"sync\"")
		}
	case "command":
		if meta.Mode != "sync" && meta.Mode != "async" {
			return fmt.Errorf("command 流水线必须声明 mode=\"sync\" 或 mode=\"async\"")
		}
	default:
		return fmt.Errorf("pipeline.kind 必须是 \"query\" 或 \"command\"")
	}
	return nil
}

type stageInfo struct {
	Name string
	Kind string
}

func extractStages(file *syntax.File) ([]stageInfo, error) {
	var (
		stages     []stageInfo
		seenHelper bool
	)
	for _, stmt := range file.Stmts {
		def, ok := stmt.(*syntax.DefStmt)
		if !ok {
			continue
		}
		name := def.Name.Name
		switch {
		case name == "guard" || strings.HasPrefix(name, "guard_"):
			if seenHelper {
				return nil, fmt.Errorf("阶段 %q 不能出现在 helper_* 之后", name)
			}
			if len(stages)%2 != 0 {
				return nil, fmt.Errorf("阶段顺序必须严格交替 guard* -> run*，在 %q 之后期望 run*", stages[len(stages)-1].Name)
			}
			stages = append(stages, stageInfo{Name: name, Kind: "guard"})
		case name == "run" || strings.HasPrefix(name, "run_"):
			if seenHelper {
				return nil, fmt.Errorf("阶段 %q 不能出现在 helper_* 之后", name)
			}
			if len(stages)%2 != 1 {
				return nil, fmt.Errorf("阶段 %q 之前缺少 guard*", name)
			}
			stages = append(stages, stageInfo{Name: name, Kind: "run"})
		case strings.HasPrefix(name, "helper_"):
			seenHelper = true
		default:
			return nil, fmt.Errorf("顶层函数 %q 必须使用 guard_ / run_ / helper_ 前缀（或命名为 guard / run）", name)
		}
	}
	if len(stages) == 0 {
		return nil, fmt.Errorf("流水线必须至少声明一对 guard* -> run* 阶段")
	}
	if len(stages)%2 != 0 {
		return nil, fmt.Errorf("guard 阶段 %q 之后必须跟随 run* 阶段", stages[len(stages)-1].Name)
	}
	return stages, nil
}

func topLevelDefs(file *syntax.File) map[string]*syntax.DefStmt {
	out := make(map[string]*syntax.DefStmt)
	for _, stmt := range file.Stmts {
		if def, ok := stmt.(*syntax.DefStmt); ok {
			out[def.Name.Name] = def
		}
	}
	return out
}

func collectSteps(n syntax.Node) []string {
	seen := map[string]struct{}{}
	var out []string
	syntax.Walk(n, func(node syntax.Node) bool {
		if node == nil {
			return false
		}
		call, ok := node.(*syntax.CallExpr)
		if !ok {
			return true
		}
		if step := stepFromCall(call); step != "" {
			if _, exists := seen[step]; !exists {
				seen[step] = struct{}{}
				out = append(out, step)
			}
		}
		return true
	})
	sort.Strings(out)
	return out
}

func stepFromCall(call *syntax.CallExpr) string {
	dot, ok := call.Fn.(*syntax.DotExpr)
	if !ok || dot.Name == nil {
		return ""
	}
	if inner, ok := dot.X.(*syntax.DotExpr); ok && inner.Name != nil {
		if ident, ok := inner.X.(*syntax.Ident); ok && ident.Name == "env" {
			return inner.Name.Name + "." + dot.Name.Name
		}
	}
	if ident, ok := dot.X.(*syntax.Ident); ok && ident.Name == "env" && dot.Name.Name == "call" {
		if len(call.Args) == 0 {
			return ""
		}
		return stringLiteral(call.Args[0])
	}
	return ""
}

func callKeywords(call *syntax.CallExpr) map[string]syntax.Expr {
	out := make(map[string]syntax.Expr)
	for _, arg := range call.Args {
		bin, ok := arg.(*syntax.BinaryExpr)
		if !ok || bin.Op != syntax.EQ {
			continue
		}
		ident, ok := bin.X.(*syntax.Ident)
		if !ok {
			continue
		}
		out[ident.Name] = bin.Y
	}
	return out
}

func stringLiteral(expr syntax.Expr) string {
	lit, ok := expr.(*syntax.Literal)
	if !ok || lit.Token != syntax.STRING {
		return ""
	}
	s, _ := lit.Value.(string)
	return s
}

func containsStep(steps []string, want string) bool {
	for _, step := range steps {
		if step == want {
			return true
		}
	}
	return false
}
