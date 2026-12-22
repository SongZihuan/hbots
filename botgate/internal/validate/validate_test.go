package validate_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SongZihuan/hbots/botgate/internal/validate"
)

func TestCheckAcceptsValidWorkspace(t *testing.T) {
	dir := writeWorkspace(t, map[string]string{
		"auth.me.star": validQuery("auth.me", `env.auth.verify(token = ctx.secret("runner", "token"))`),
	})
	report := checkPipelinesDir(dir, nil)
	if report.Failed() {
		t.Fatalf("expected valid workspace to pass, got %v", report.Error())
	}
}

func TestCheckRejectsMissingPipelinesDir(t *testing.T) {
	report := validate.Check(validate.Options{})
	if !report.Failed() || !hasCode(report, "config.required") {
		t.Fatalf("expected missing pipelines_dir to fail, got %v", report.Error())
	}
}

func TestCheckRejectsUnreadablePipelinesDir(t *testing.T) {
	dir := writeWorkspace(t, nil)
	if err := os.RemoveAll(filepath.Join(dir, "pipelines")); err != nil {
		t.Fatal(err)
	}
	report := checkPipelinesDir(dir, nil)
	if !report.Failed() || !hasCode(report, "path.unreadable") {
		t.Fatalf("expected missing pipelines dir to fail, got %v", report.Error())
	}
}

func TestCheckRejectsStarSyntaxError(t *testing.T) {
	dir := writeWorkspace(t, map[string]string{
		"broken.star": "pipeline(name = \"broken\", kind = \"query\"\ndef guard(ctx, inputs):\n    return True\n",
	})
	report := checkPipelinesDir(dir, nil)
	if !report.Failed() || !hasCode(report, "star.syntax") {
		t.Fatalf("expected syntax error, got %v", report.Error())
	}
	if report.Issues[0].Line == 0 {
		t.Fatalf("expected syntax issue to include a line number, got %+v", report.Issues)
	}
}

func TestCheckRejectsInvalidPipelineMetadata(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "missing pipeline call",
			src: `def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return {}
`,
		},
		{
			name: "query async",
			src: `pipeline(name = "bad-query", kind = "query", mode = "async")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return {}
`,
		},
		{
			name: "command missing mode",
			src: `pipeline(name = "bad-command", kind = "command")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return {}
`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeWorkspace(t, map[string]string{"bad.star": tc.src})
			report := checkPipelinesDir(dir, nil)
			if !report.Failed() || !hasCode(report, "star.pipeline") {
				t.Fatalf("expected illegal pipeline metadata to fail, got %v", report.Error())
			}
		})
	}
}

func TestCheckRejectsUnregisteredStep(t *testing.T) {
	dir := writeWorkspace(t, map[string]string{
		"badstep.star": validQuery("bad-step", `env.not_a_plugin.do()`),
	})
	report := checkPipelinesDir(dir, nil)
	if !report.Failed() || !hasCode(report, "star.step") {
		t.Fatalf("expected unknown step to fail, got %v", report.Error())
	}
	if !strings.Contains(report.Error().Error(), "not_a_plugin.do") {
		t.Fatalf("expected unknown step name in error, got %v", report.Error())
	}
}

func TestCheckHonorsDisabledPluginSteps(t *testing.T) {
	disabled := false
	dir := writeWorkspace(t, map[string]string{
		"secure.star": validQuery("secure-pipe", `env.auth.verify(token = ctx.secret("runner", "token"))`),
	})
	report := checkPipelinesDir(dir, map[string]validate.PluginSpec{
		"auth": {Enabled: &disabled},
	})
	if !report.Failed() || !hasCode(report, "star.step") {
		t.Fatalf("expected disabled auth.verify to fail, got %v", report.Error())
	}
}

func TestCheckRunsExtraRules(t *testing.T) {
	dir := writeWorkspace(t, map[string]string{
		"auth.me.star": validQuery("auth.me", `env.auth.verify(token = ctx.secret("runner", "token"))`),
	})
	rule := stubRule{}
	report := validate.Check(validate.Options{PipelinesDir: filepath.Join(dir, "pipelines"), Rules: []validate.Rule{rule}})
	if !report.Failed() || !hasCode(report, "custom.demo") {
		t.Fatalf("expected extra rule to run, got %v", report.Error())
	}
}

func TestReportWarningDoesNotFail(t *testing.T) {
	report := validate.Report{Issues: []validate.Issue{{
		Severity: validate.SeverityWarning,
		Code:     "demo.warn",
		Message:  "note",
	}}}
	if report.Failed() {
		t.Fatal("warning-only report should not fail")
	}
}

func validQuery(name, guardBody string) string {
	return `pipeline(name = "` + name + `", kind = "query")
def guard(ctx, inputs, env):
    ` + guardBody + `
    return True
def run(ctx, inputs, env):
    return env.sys.list_pipelines()
`
}

func writeWorkspace(t *testing.T, stars map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "pipelines"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, src := range stars {
		if err := os.WriteFile(filepath.Join(dir, "pipelines", name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func checkPipelinesDir(dir string, plugins map[string]validate.PluginSpec) validate.Report {
	return validate.Check(validate.Options{PipelinesDir: filepath.Join(dir, "pipelines"), Plugins: plugins})
}

type stubRule struct{}

func (stubRule) Code() string { return "custom.demo" }

func (stubRule) Check(script validate.Script) []validate.Issue {
	return []validate.Issue{{
		Severity: validate.SeverityError,
		Code:     "custom.demo",
		File:     script.Path,
		Line:     1,
		Message:  "extra rule fired",
	}}
}

func hasCode(report validate.Report, code string) bool {
	for _, issue := range report.Issues {
		if issue.Code == code {
			return true
		}
	}
	return false
}
