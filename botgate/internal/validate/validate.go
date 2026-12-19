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
	file, err := (&syntax.FileOptions{}).Parse(fileName, source, syntax.RetainComments)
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

	exempt := hasAllowUnauthenticatedDirective(file)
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
	Name        string
	Kind        string
	Mode        string
	Description string
	MaxDepth    *int
	MaxCalls    *int
}

var pipelineParamOrder = []string{"name", "kind", "mode", "description", "inputs", "max_depth", "max_calls"}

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

	bound, err := bindPipelineArgs(found)
	if err != nil {
		return pipelineMeta{}, err
	}
	name, err := requireStringArg(bound["name"], "pipeline.name")
	if err != nil {
		return pipelineMeta{}, err
	}
	kind, err := requireStringArg(bound["kind"], "pipeline.kind")
	if err != nil {
		return pipelineMeta{}, err
	}
	mode, err := optionalStringArg(bound["mode"], "pipeline.mode")
	if err != nil {
		return pipelineMeta{}, err
	}
	description, err := optionalStringArg(bound["description"], "pipeline.description")
	if err != nil {
		return pipelineMeta{}, err
	}
	meta := pipelineMeta{
		Name:        name,
		Kind:        kind,
		Mode:        mode,
		Description: description,
	}
	if meta.Name == "" {
		return pipelineMeta{}, fmt.Errorf("pipeline.name 不能为空")
	}
	if meta.Kind == "query" && meta.Mode == "" {
		meta.Mode = "sync"
	}
	if expr, ok := bound["inputs"]; ok && !isNone(expr) {
		if err := validateInputsDict(expr); err != nil {
			return pipelineMeta{}, err
		}
	}
	if expr, ok := bound["max_depth"]; ok && !isNone(expr) {
		v, err := intLiteral(expr)
		if err != nil {
			return pipelineMeta{}, fmt.Errorf("pipeline.max_depth 必须是整数")
		}
		meta.MaxDepth = &v
	}
	if expr, ok := bound["max_calls"]; ok && !isNone(expr) {
		v, err := intLiteral(expr)
		if err != nil {
			return pipelineMeta{}, fmt.Errorf("pipeline.max_calls 必须是整数")
		}
		meta.MaxCalls = &v
	}
	return meta, nil
}

func bindPipelineArgs(call *syntax.CallExpr) (map[string]syntax.Expr, error) {
	allowed := map[string]struct{}{}
	for _, name := range pipelineParamOrder {
		allowed[name] = struct{}{}
	}
	bound := make(map[string]syntax.Expr)
	pos := 0
	seenKeyword := false
	for _, arg := range call.Args {
		if bin, ok := arg.(*syntax.BinaryExpr); ok && bin.Op == syntax.EQ {
			seenKeyword = true
			ident, ok := bin.X.(*syntax.Ident)
			if !ok {
				return nil, fmt.Errorf("pipeline(...) 关键字参数名必须是标识符")
			}
			if _, ok := allowed[ident.Name]; !ok {
				return nil, fmt.Errorf("pipeline(...) 包含未知参数 %q", ident.Name)
			}
			if _, dup := bound[ident.Name]; dup {
				return nil, fmt.Errorf("pipeline(...) 参数 %q 重复", ident.Name)
			}
			bound[ident.Name] = bin.Y
			continue
		}
		if unary, ok := arg.(*syntax.UnaryExpr); ok && unary.Op == syntax.STARSTAR {
			seenKeyword = true
			if err := bindSplatKeywords(bound, allowed, unary.X); err != nil {
				return nil, err
			}
			continue
		}
		if seenKeyword {
			return nil, fmt.Errorf("pipeline(...) 位置参数不能出现在关键字参数之后")
		}
		if pos >= len(pipelineParamOrder) {
			return nil, fmt.Errorf("pipeline(...) 位置参数过多")
		}
		name := pipelineParamOrder[pos]
		pos++
		if _, dup := bound[name]; dup {
			return nil, fmt.Errorf("pipeline(...) 参数 %q 重复", name)
		}
		bound[name] = arg
	}
	if _, ok := bound["name"]; !ok {
		return nil, fmt.Errorf("pipeline.name 不能为空")
	}
	if _, ok := bound["kind"]; !ok {
		return nil, fmt.Errorf("pipeline.kind 必须是 \"query\" 或 \"command\"")
	}
	return bound, nil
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
	if meta.MaxDepth != nil && *meta.MaxDepth < -1 {
		return fmt.Errorf("pipeline max_depth must be >= -1")
	}
	if meta.MaxCalls != nil && *meta.MaxCalls < -1 {
		return fmt.Errorf("pipeline max_calls must be >= -1")
	}
	return nil
}

func hasAllowUnauthenticatedDirective(file *syntax.File) bool {
	if file == nil {
		return false
	}
	found := false
	check := func(comments []syntax.Comment) {
		for _, comment := range comments {
			if strings.TrimSpace(comment.Text) == AllowUnauthenticatedComment {
				found = true
			}
		}
	}
	if comments := file.Comments(); comments != nil {
		check(comments.Before)
		check(comments.Suffix)
		check(comments.After)
	}
	syntax.Walk(file, func(node syntax.Node) bool {
		if node == nil || found {
			return false
		}
		if comments := node.Comments(); comments != nil {
			check(comments.Before)
			check(comments.Suffix)
			check(comments.After)
		}
		return true
	})
	return found
}

func bindSplatKeywords(bound map[string]syntax.Expr, allowed map[string]struct{}, expr syntax.Expr) error {
	dict, ok := expr.(*syntax.DictExpr)
	if !ok {
		return fmt.Errorf("pipeline(...) 的 ** 展开必须是静态字典")
	}
	for _, item := range dict.List {
		entry, ok := item.(*syntax.DictEntry)
		if !ok || !isStringLiteral(entry.Key) {
			return fmt.Errorf("pipeline(...) 的 ** 字典键必须是字符串")
		}
		name := stringLiteral(entry.Key)
		if _, ok := allowed[name]; !ok {
			return fmt.Errorf("pipeline(...) 包含未知参数 %q", name)
		}
		if _, dup := bound[name]; dup {
			return fmt.Errorf("pipeline(...) 参数 %q 重复", name)
		}
		bound[name] = entry.Value
	}
	return nil
}

func validateInputsDict(expr syntax.Expr) error {
	dict, ok := expr.(*syntax.DictExpr)
	if !ok {
		return fmt.Errorf("inputs schema must map string -> string")
	}
	for _, item := range dict.List {
		entry, ok := item.(*syntax.DictEntry)
		if !ok || !isStringLiteral(entry.Key) || !isStringLiteral(entry.Value) {
			return fmt.Errorf("inputs schema must map string -> string")
		}
	}
	return nil
}

func requireStringArg(expr syntax.Expr, field string) (string, error) {
	if expr == nil {
		return "", fmt.Errorf("%s 不能为空", field)
	}
	if !isStringLiteral(expr) {
		return "", fmt.Errorf("%s 必须是字符串", field)
	}
	return stringLiteral(expr), nil
}

func optionalStringArg(expr syntax.Expr, field string) (string, error) {
	if expr == nil || isNone(expr) {
		return "", nil
	}
	if !isStringLiteral(expr) {
		return "", fmt.Errorf("%s 必须是字符串", field)
	}
	return stringLiteral(expr), nil
}

func isStringLiteral(expr syntax.Expr) bool {
	lit, ok := expr.(*syntax.Literal)
	return ok && lit.Token == syntax.STRING
}

func isNone(expr syntax.Expr) bool {
	ident, ok := expr.(*syntax.Ident)
	return ok && ident.Name == "None"
}

func intLiteral(expr syntax.Expr) (int, error) {
	switch v := expr.(type) {
	case *syntax.Literal:
		if v.Token != syntax.INT {
			return 0, fmt.Errorf("not an int")
		}
		switch n := v.Value.(type) {
		case int64:
			return int(n), nil
		case int:
			return n, nil
		default:
			return 0, fmt.Errorf("not an int")
		}
	case *syntax.UnaryExpr:
		if v.Op != syntax.MINUS {
			return 0, fmt.Errorf("not an int")
		}
		n, err := intLiteral(v.X)
		if err != nil {
			return 0, err
		}
		return -n, nil
	default:
		return 0, fmt.Errorf("not an int")
	}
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
