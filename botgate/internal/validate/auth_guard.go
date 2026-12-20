package validate

import (
	"strings"

	"go.starlark.net/syntax"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
)

const (
	// AllowUnauthenticatedComment is the exact public-pipeline exemption directive.
	AllowUnauthenticatedComment = "# botgate:allow-unauthenticated"
	authGuardCode               = "star.auth_guard"
	authVerifyStep              = "auth.verify"
)

// AuthGuardRule requires every non-public pipeline guard to call env.auth.verify.
type AuthGuardRule struct{}

func (AuthGuardRule) Code() string { return authGuardCode }

func (AuthGuardRule) Check(script Script) []Issue {
	file := script.File
	if file == nil && strings.TrimSpace(script.Source) != "" {
		parsed, err := (&syntax.FileOptions{}).Parse(script.Path, script.Source, syntax.RetainComments)
		if err != nil {
			return nil
		}
		file = parsed
	}
	if file == nil || hasAllowUnauthenticated(file) {
		return nil
	}

	guards, missing := collectGuardEntries(file, script.Pipeline)
	if len(guards) == 0 && len(missing) == 0 {
		return []Issue{authGuardIssue(script.Path, firstLine(file), "缺少 guard/guard_* 阶段：非公开流水线必须在 guard 中调用 env.auth.verify(...)；若确需公开访问，请添加精确注释 "+AllowUnauthenticatedComment)}
	}

	var issues []Issue
	for _, name := range missing {
		issues = append(issues, authGuardIssue(script.Path, pipelineLine(file), "pipeline(...) 绑定的 guard 入口 "+name+" 未定义；请实现该函数并在其中调用 env.auth.verify(...)"))
	}
	for _, def := range guards {
		line := int(def.Name.NamePos.Line)
		if guardBodyEmpty(def) {
			issues = append(issues, authGuardIssue(script.Path, line, "guard 阶段 "+def.Name.Name+" 为空：非公开流水线必须在 guard 中调用 env.auth.verify(...)；若确需公开访问，请添加精确注释 "+AllowUnauthenticatedComment))
			continue
		}
		if !guardCallsAuthVerify(def) {
			issues = append(issues, authGuardIssue(script.Path, line, "guard 阶段 "+def.Name.Name+" 未调用 env.auth.verify(...)；请在该 guard 内完成鉴权，或为公开流水线添加精确注释 "+AllowUnauthenticatedComment))
		}
	}
	return issues
}

func authGuardIssue(file string, line int, message string) Issue {
	return Issue{Severity: SeverityError, Code: authGuardCode, File: file, Line: line, Message: message}
}

func hasAllowUnauthenticated(file *syntax.File) bool {
	found := false
	visit := func(n syntax.Node) {
		if n == nil || found {
			return
		}
		comments := n.Comments()
		if comments == nil {
			return
		}
		for _, group := range [][]syntax.Comment{comments.Before, comments.Suffix, comments.After} {
			for _, comment := range group {
				if strings.TrimSpace(comment.Text) == AllowUnauthenticatedComment {
					found = true
					return
				}
			}
		}
	}
	visit(file)
	syntax.Walk(file, func(n syntax.Node) bool {
		if n == nil || found {
			return false
		}
		visit(n)
		return !found
	})
	return found
}

func collectGuardEntries(file *syntax.File, parsed *gate.Pipeline) ([]*syntax.DefStmt, []string) {
	defs := topLevelDefs(file)
	seen := map[string]struct{}{}
	var guards []*syntax.DefStmt
	var missing []string
	add := func(name string) {
		if name == "" {
			return
		}
		if _, dup := seen[name]; dup {
			return
		}
		seen[name] = struct{}{}
		if def, ok := defs[name]; ok {
			guards = append(guards, def)
			return
		}
		missing = append(missing, name)
	}
	if parsed != nil {
		for _, stage := range parsed.Stages {
			if stage.Kind == gate.StageGuard {
				add(stage.Name)
			}
		}
	}
	for _, stmt := range file.Stmts {
		if def, ok := stmt.(*syntax.DefStmt); ok && isGuardName(def.Name.Name) {
			add(def.Name.Name)
		}
	}
	for _, name := range pipelineBoundGuards(file) {
		add(name)
	}
	return guards, missing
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

func isGuardName(name string) bool {
	return name == "guard" || strings.HasPrefix(name, "guard_")
}

func pipelineBoundGuards(file *syntax.File) []string {
	var names []string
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
		for _, arg := range call.Args {
			bin, ok := arg.(*syntax.BinaryExpr)
			if !ok || bin.Op != syntax.EQ {
				continue
			}
			key, ok := bin.X.(*syntax.Ident)
			if !ok || key.Name != "guard" {
				continue
			}
			if rhs, ok := bin.Y.(*syntax.Ident); ok {
				names = append(names, rhs.Name)
			}
		}
	}
	return names
}

func guardBodyEmpty(def *syntax.DefStmt) bool {
	if def == nil || len(def.Body) == 0 {
		return true
	}
	for _, stmt := range def.Body {
		if _, ok := stmt.(*syntax.BranchStmt); ok {
			continue
		}
		if ret, ok := stmt.(*syntax.ReturnStmt); ok && (ret.Result == nil || isTrueIdent(ret.Result)) {
			continue
		}
		return false
	}
	return true
}

func isTrueIdent(expr syntax.Expr) bool {
	ident, ok := expr.(*syntax.Ident)
	return ok && ident.Name == "True"
}

func guardCallsAuthVerify(def *syntax.DefStmt) bool { return reachableAuthVerify(def.Body) }

func reachableAuthVerify(stmts []syntax.Stmt) bool {
	for _, stmt := range stmts {
		switch s := stmt.(type) {
		case *syntax.DefStmt:
			continue
		case *syntax.ReturnStmt:
			return exprCallsAuthVerify(s.Result)
		case *syntax.ExprStmt:
			if exprCallsAuthVerify(s.X) {
				return true
			}
		case *syntax.AssignStmt:
			if exprCallsAuthVerify(s.LHS) || exprCallsAuthVerify(s.RHS) {
				return true
			}
		case *syntax.IfStmt:
			if exprCallsAuthVerify(s.Cond) || reachableAuthVerify(s.True) || reachableAuthVerify(s.False) {
				return true
			}
		case *syntax.ForStmt:
			if exprCallsAuthVerify(s.X) || reachableAuthVerify(s.Body) {
				return true
			}
		case *syntax.WhileStmt:
			if exprCallsAuthVerify(s.Cond) || reachableAuthVerify(s.Body) {
				return true
			}
		}
	}
	return false
}

func exprCallsAuthVerify(expr syntax.Expr) bool {
	if expr == nil {
		return false
	}
	found := false
	syntax.Walk(expr, func(n syntax.Node) bool {
		if n == nil || found {
			return false
		}
		if _, ok := n.(*syntax.LambdaExpr); ok {
			return false
		}
		if call, ok := n.(*syntax.CallExpr); ok {
			if name, _ := stepFromCall(call); name == authVerifyStep {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

func firstLine(file *syntax.File) int {
	if file == nil || len(file.Stmts) == 0 {
		return 1
	}
	start, _ := file.Stmts[0].Span()
	if start.Line == 0 {
		return 1
	}
	return int(start.Line)
}

func pipelineLine(file *syntax.File) int {
	for _, stmt := range file.Stmts {
		exprStmt, ok := stmt.(*syntax.ExprStmt)
		if !ok {
			continue
		}
		call, ok := exprStmt.X.(*syntax.CallExpr)
		if !ok {
			continue
		}
		if ident, ok := call.Fn.(*syntax.Ident); ok && ident.Name == "pipeline" {
			start, _ := call.Span()
			return int(start.Line)
		}
	}
	return firstLine(file)
}
