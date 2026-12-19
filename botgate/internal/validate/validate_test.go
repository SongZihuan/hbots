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

func TestCheckExemptionRequiresStandaloneDirective(t *testing.T) {
	dir := t.TempDir()
	writeStar(t, dir, "quoted.star", `pipeline(name = "quoted-pipe", kind = "query")
def guard(ctx, inputs, env):
    ctx.log("do not use # botgate:allow-unauthenticated here")
    return True
def run(ctx, inputs, env):
    return {}
`)
	writeStar(t, dir, "mentioned.star", `# please do not add botgate:allow-unauthenticated unless public
pipeline(name = "mentioned-pipe", kind = "query")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return {}
`)
	report := validate.Check(validate.Options{PipelinesDir: dir})
	if report.OK() {
		t.Fatal("expected quoted or mentioned exemption text to keep the auth guard")
	}
	if !strings.Contains(report.Error().Error(), "quoted-pipe") || !strings.Contains(report.Error().Error(), "mentioned-pipe") {
		t.Fatalf("expected both pipelines to fail auth guard, got %v", report.Error())
	}
}

func TestCheckDoesNotExemptMarkerInsideString(t *testing.T) {
	dir := t.TempDir()
	writeStar(t, dir, "string.star", `pipeline(name = "string-pipe", kind = "query")
def guard(ctx, inputs, env):
    msg = """
# botgate:allow-unauthenticated
"""
    ctx.log(msg)
    return True
def run(ctx, inputs, env):
    return {}
`)
	report := validate.Check(validate.Options{PipelinesDir: dir})
	if report.OK() {
		t.Fatal("expected exemption marker inside a string to keep the auth guard")
	}
}

func TestCheckAcceptsSplatPipelineMetadata(t *testing.T) {
	dir := t.TempDir()
	writeStar(t, dir, "splat.star", `pipeline(name = "splat-pipe", kind = "query", **{"description": "from splat"})
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return {}
`)
	report := validate.Check(validate.Options{PipelinesDir: dir})
	if !report.OK() {
		t.Fatalf("expected static splat metadata to pass, got %v", report.Error())
	}
}

func TestCheckAcceptsPositionalPipelineMetadata(t *testing.T) {
	dir := t.TempDir()
	writeStar(t, dir, "positional.star", `pipeline("auth.me", "query")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return {}
`)
	report := validate.Check(validate.Options{PipelinesDir: dir})
	if !report.OK() {
		t.Fatalf("expected positional pipeline metadata to pass, got %v", report.Error())
	}
}

func TestCheckRejectsInvalidPipelineMetadata(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want string
	}{
		{
			name: "unknown keyword",
			src: `pipeline(name = "bad-meta", kind = "query", owner = "ops")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return {}
`,
			want: "未知参数",
		},
		{
			name: "invalid max_depth",
			src: `pipeline(name = "bad-depth", kind = "query", max_depth = "3")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return {}
`,
			want: "max_depth",
		},
		{
			name: "invalid inputs",
			src: `pipeline(name = "bad-inputs", kind = "query", inputs = {"to": 1})
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return {}
`,
			want: "inputs schema",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeStar(t, dir, "bad.star", tc.src)
			report := validate.Check(validate.Options{PipelinesDir: dir})
			if report.OK() {
				t.Fatalf("expected invalid metadata to fail")
			}
			if !strings.Contains(report.Error().Error(), tc.want) {
				t.Fatalf("expected error containing %q, got %v", tc.want, report.Error())
			}
		})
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
