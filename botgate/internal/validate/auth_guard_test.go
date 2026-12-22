package validate_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.starlark.net/syntax"

	"github.com/SongZihuan/hbots/botgate/internal/internal/pipeline"
	"github.com/SongZihuan/hbots/botgate/internal/validate"
)

func TestAuthGuardAllowsVerifyInGuard(t *testing.T) {
	dir := writeWorkspace(t, map[string]string{
		"secure.star": validQuery("secure-pipe", `env.auth.verify(token = ctx.secret("runner", "token"))`),
	})
	report := validate.Check(validate.Options{PipelinesDir: filepath.Join(dir, "pipelines")})
	if report.Failed() {
		t.Fatalf("expected env.auth.verify in guard to pass, got %v", report.Error())
	}
}

func TestAuthGuardAllowsEnvCallVerify(t *testing.T) {
	dir := writeWorkspace(t, map[string]string{
		"secure.star": validQuery("secure-pipe", `env.call("auth.verify", token = ctx.secret("runner", "token"))`),
	})
	report := validate.Check(validate.Options{PipelinesDir: filepath.Join(dir, "pipelines")})
	if report.Failed() {
		t.Fatalf("expected env.call(\"auth.verify\") in guard to pass, got %v", report.Error())
	}
}

func TestAuthGuardRejectsMissingVerify(t *testing.T) {
	src := `pipeline(name = "open-pipe", kind = "query")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return env.sys.list_pipelines()
`
	dir := writeWorkspace(t, map[string]string{"open.star": src})
	report := validate.Check(validate.Options{PipelinesDir: filepath.Join(dir, "pipelines")})
	if !report.Failed() || !hasCode(report, "star.auth_guard") {
		t.Fatalf("expected missing auth.verify to fail, got %v", report.Error())
	}
	issue := firstIssue(report, "star.auth_guard")
	if issue.Line != 2 {
		t.Fatalf("expected guard line 2, got %+v", issue)
	}
	if issue.File == "" || !strings.Contains(issue.File, "open.star") {
		t.Fatalf("expected file path in diagnostic, got %+v", issue)
	}
	if !strings.Contains(issue.Message, "env.auth.verify") || !strings.Contains(issue.Message, validate.AllowUnauthenticatedComment) {
		t.Fatalf("expected repair hint in message, got %q", issue.Message)
	}
}

func TestAuthGuardAllowsExactExemptionComment(t *testing.T) {
	src := `# botgate:allow-unauthenticated
pipeline(name = "public-pipe", kind = "query")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return env.sys.list_pipelines()
`
	dir := writeWorkspace(t, map[string]string{"public.star": src})
	report := validate.Check(validate.Options{PipelinesDir: filepath.Join(dir, "pipelines")})
	if report.Failed() {
		t.Fatalf("expected exact exemption comment to pass, got %v", report.Error())
	}
}

func TestAuthGuardRejectsExemptionInsideString(t *testing.T) {
	src := `pipeline(name = "fake-public", kind = "query")
def guard(ctx, inputs, env):
    note = "# botgate:allow-unauthenticated"
    return True
def run(ctx, inputs, env):
    return env.sys.list_pipelines()
`
	dir := writeWorkspace(t, map[string]string{"fake.star": src})
	report := validate.Check(validate.Options{PipelinesDir: filepath.Join(dir, "pipelines")})
	if !report.Failed() || !hasCode(report, "star.auth_guard") {
		t.Fatalf("expected string-literal exemption text not to waive the rule, got %v", report.Error())
	}
}

func TestAuthGuardRejectsUnrelatedComment(t *testing.T) {
	src := `# allow unauthenticated access
# botgate:allow-unauthenticated please
pipeline(name = "noted-pipe", kind = "query")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return env.sys.list_pipelines()
`
	dir := writeWorkspace(t, map[string]string{"noted.star": src})
	report := validate.Check(validate.Options{PipelinesDir: filepath.Join(dir, "pipelines")})
	if !report.Failed() || !hasCode(report, "star.auth_guard") {
		t.Fatalf("expected unrelated comments not to waive the rule, got %v", report.Error())
	}
}

func TestAuthGuardRejectsVerifyAfterReturn(t *testing.T) {
	src := `pipeline(name = "dead-auth", kind = "query")
def guard(ctx, inputs, env):
    return True
    env.auth.verify(token = ctx.secret("runner", "token"))
def run(ctx, inputs, env):
    return env.sys.list_pipelines()
`
	dir := writeWorkspace(t, map[string]string{"dead.star": src})
	report := validate.Check(validate.Options{PipelinesDir: filepath.Join(dir, "pipelines")})
	if !report.Failed() || !hasCode(report, "star.auth_guard") {
		t.Fatalf("expected verify after return to fail, got %v", report.Error())
	}
}

func TestAuthGuardRejectsVerifyOnlyInUnusedLambda(t *testing.T) {
	src := `pipeline(name = "lambda-auth", kind = "query")
def guard(ctx, inputs, env):
    unused = lambda: env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return env.sys.list_pipelines()
`
	dir := writeWorkspace(t, map[string]string{"lambda.star": src})
	report := validate.Check(validate.Options{PipelinesDir: filepath.Join(dir, "pipelines")})
	if !report.Failed() || !hasCode(report, "star.auth_guard") {
		t.Fatalf("expected unused lambda auth.verify to fail, got %v", report.Error())
	}
}

func TestAuthGuardRejectsVerifyOnlyInNestedDef(t *testing.T) {
	src := `pipeline(name = "nested-auth", kind = "query")
def guard(ctx, inputs, env):
    def unused():
        env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return env.sys.list_pipelines()
`
	dir := writeWorkspace(t, map[string]string{"nested.star": src})
	report := validate.Check(validate.Options{PipelinesDir: filepath.Join(dir, "pipelines")})
	if report.Failed() && hasCode(report, "star.syntax") {
		t.Skip("nested def is rejected by Starlark parser")
	}
	if !report.Failed() || !hasCode(report, "star.auth_guard") {
		t.Fatalf("expected nested unused def auth.verify to fail, got %v", report.Error())
	}
}

func TestAuthGuardRejectsVerifyOnlyInRun(t *testing.T) {
	src := `pipeline(name = "late-auth", kind = "query")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return env.sys.list_pipelines()
`
	dir := writeWorkspace(t, map[string]string{"late.star": src})
	report := validate.Check(validate.Options{PipelinesDir: filepath.Join(dir, "pipelines")})
	if !report.Failed() || !hasCode(report, "star.auth_guard") {
		t.Fatalf("expected verify only in run to fail, got %v", report.Error())
	}
	issue := firstIssue(report, "star.auth_guard")
	if issue.Line != 2 {
		t.Fatalf("expected diagnostic on guard line 2, got %+v", issue)
	}
}

func TestAuthGuardRejectsEmptyGuard(t *testing.T) {
	src := `pipeline(name = "empty-guard", kind = "query")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return env.sys.list_pipelines()
`
	issues := checkAuthGuardSource(t, "empty.star", src)
	if len(issues) == 0 || issues[0].Code != "star.auth_guard" {
		t.Fatalf("expected empty guard to fail, got %+v", issues)
	}
	if issues[0].Line != 2 {
		t.Fatalf("expected empty guard line 2, got %+v", issues[0])
	}
	if !strings.Contains(issues[0].Message, "为空") && !strings.Contains(issues[0].Message, "未调用") {
		t.Fatalf("expected empty/missing-verify hint, got %q", issues[0].Message)
	}
}

func TestAuthGuardRejectsMissingGuard(t *testing.T) {
	src := `pipeline(name = "no-guard", kind = "query")
def run(ctx, inputs, env):
    return env.sys.list_pipelines()
`
	issues := checkAuthGuardSource(t, "noguard.star", src)
	if len(issues) == 0 || issues[0].Code != "star.auth_guard" {
		t.Fatalf("expected missing guard to fail, got %+v", issues)
	}
	if issues[0].Line == 0 {
		t.Fatalf("expected missing-guard diagnostic to include a line number, got %+v", issues[0])
	}
}

func TestAuthGuardChecksNamedGuardStage(t *testing.T) {
	src := `pipeline(name = "named-guard", kind = "command", mode = "sync")
def guard_request(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run_request(ctx, inputs, env):
    return {"ok": True}
`
	dir := writeWorkspace(t, map[string]string{"named.star": src})
	report := validate.Check(validate.Options{PipelinesDir: filepath.Join(dir, "pipelines")})
	if report.Failed() {
		t.Fatalf("expected guard_* with auth.verify to pass, got %v", report.Error())
	}
}

func TestAuthGuardRejectsSecondGuardWithoutVerify(t *testing.T) {
	src := `pipeline(name = "staged", kind = "command", mode = "sync")
def guard_preflight(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run_request(ctx, inputs, env):
    return {"ok": True}
def guard_deploy(ctx, inputs, env):
    return True
def run_deploy(ctx, inputs, env):
    return {"ok": True}
`
	dir := writeWorkspace(t, map[string]string{"staged.star": src})
	report := validate.Check(validate.Options{PipelinesDir: filepath.Join(dir, "pipelines")})
	if !report.Failed() || !hasCode(report, "star.auth_guard") {
		t.Fatalf("expected second guard without verify to fail, got %v", report.Error())
	}
	issue := firstIssue(report, "star.auth_guard")
	if issue.Line != 7 {
		t.Fatalf("expected diagnostic on guard_deploy line 7, got %+v", issue)
	}
}

func TestAuthGuardAcceptsDemoPipelines(t *testing.T) {
	srcDir := filepath.Join("..", "..", "..", "hbots", "internal", "demo", "resource", "pipelines")
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		t.Fatal(err)
	}
	stars := map[string]string{}
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".star" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(srcDir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		stars[entry.Name()] = string(data)
	}
	if len(stars) == 0 {
		t.Fatal("expected demo pipelines")
	}
	dir := writeWorkspace(t, stars)
	report := validate.Check(validate.Options{PipelinesDir: filepath.Join(dir, "pipelines")})
	if report.Failed() {
		t.Fatalf("expected demo pipelines to pass default auth guard, got %v", report.Error())
	}
}

func checkAuthGuardSource(t *testing.T, name, src string) []validate.Issue {
	t.Helper()
	file, err := (&syntax.FileOptions{}).Parse(name, src, syntax.RetainComments)
	if err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	parsed, _ := pipeline.ParseStarlark(name, src)
	return validate.AuthGuardRule{}.Check(validate.Script{
		Path:     name,
		Source:   src,
		File:     file,
		Pipeline: parsed,
	})
}

func firstIssue(report validate.Report, code string) validate.Issue {
	for _, issue := range report.Issues {
		if issue.Code == code {
			return issue
		}
	}
	return validate.Issue{}
}
