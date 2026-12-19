package validate_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SongZihuan/hbots/botgate/internal/pluginhost"
	"github.com/SongZihuan/hbots/botgate/internal/validate"
)

func TestCheckRejectsMissingAuthVerify(t *testing.T) {
	dir := t.TempDir()
	writeStar(t, dir, "open.star", `pipeline(name = "open-pipe", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return {}
`)

	report := validate.Check(validate.Options{PipelinesDir: dir})
	if report.OK() {
		t.Fatal("expected missing auth.verify to fail validation")
	}
	err := report.Error()
	if err == nil || !strings.Contains(err.Error(), "open-pipe") || !strings.Contains(err.Error(), "env.auth.verify") {
		t.Fatalf("expected Chinese error naming pipeline and missing item, got %v", err)
	}
}

func TestCheckAllowsAuthVerifyAndPublicExemption(t *testing.T) {
	dir := t.TempDir()
	writeStar(t, dir, "secure.star", `pipeline(name = "secure-pipe", kind = "query")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return env.sys.list_pipelines()
`)
	writeStar(t, dir, "public.star", `# botgate:allow-unauthenticated
pipeline(name = "public-pipe", kind = "query")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return {"ok": True}
`)

	report := validate.Check(validate.Options{PipelinesDir: dir})
	if !report.OK() {
		t.Fatalf("expected authenticated and public pipelines to pass, got %v", report.Error())
	}
}

func TestCheckRejectsUnknownStep(t *testing.T) {
	dir := t.TempDir()
	writeStar(t, dir, "badstep.star", `pipeline(name = "bad-step", kind = "command", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return env.not_a_plugin.do()
`)
	report := validate.Check(validate.Options{PipelinesDir: dir})
	if report.OK() {
		t.Fatal("expected unknown step to fail")
	}
	if !strings.Contains(report.Error().Error(), "not_a_plugin.do") {
		t.Fatalf("expected unknown step in error, got %v", report.Error())
	}
}

func TestCheckHonorsDisabledAuthPluginForStepExistence(t *testing.T) {
	dir := t.TempDir()
	writeStar(t, dir, "secure.star", `pipeline(name = "secure-pipe", kind = "query")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return {}
`)
	disabled := false
	report := validate.Check(validate.Options{
		PipelinesDir: dir,
		Plugins: map[string]pluginhost.Spec{
			"auth": {Enabled: &disabled},
		},
	})
	if report.OK() {
		t.Fatal("expected auth.verify to be rejected when auth plugin is disabled")
	}
}

func writeStar(t *testing.T, dir, name, src string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}
