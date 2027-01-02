package script_test

import (
	"strings"
	"testing"

	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	"github.com/SongZihuan/hbots/botgate/script"
)

func TestSyncCtxHidesAsyncMethods(t *testing.T) {
	p, err := script.ParseStarlark("inspect.star", `pipeline(name = "inspect", kind = "query")
def guard(ctx, inputs):
    return True
def run(ctx, inputs):
    return {"attrs": dir(ctx)}
`)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	out, err := runSingle(p, "run", commonpipeline.StageRun, nil, newStubRuntime(p))
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	attrs, _ := out["attrs"].([]any)
	for _, a := range attrs {
		if a == "sleep" || a == "wait_event" || a == "caller_id" {
			t.Fatalf("sync query ctx must not expose %q in dir(ctx): %v", a, attrs)
		}
	}

	p2, err := script.ParseStarlark("bad-sync.star", `pipeline(name = "bad-sync", kind = "command", mode = "sync")
def guard(ctx, inputs):
    return True
def run(ctx, inputs):
    ctx.wait_event(event = "x")
    return {}
`)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	_, err = runSingle(p2, "run", commonpipeline.StageRun, nil, newStubRuntime(p2))
	if err == nil || !strings.Contains(err.Error(), "has no .wait_event") {
		t.Fatalf("expected missing .wait_event attribute error, got %v", err)
	}
}

func TestCtxQueryAndCommandVisibilityAndSecretForwarding(t *testing.T) {
	qPipe, err := script.ParseStarlark("q.star", `pipeline(name = "q", kind = "query")
def guard(ctx, inputs):
    return True
def run(ctx, inputs):
    res = ctx.query("child-q", {"tok": ctx.secret("API_KEY")})
    return {"attrs": dir(ctx), "res": res}
`)
	if err != nil {
		t.Fatalf("parse q: %v", err)
	}
	qRT := newStubRuntime(qPipe)
	qRT.runnerSecrets = map[string]string{"token": "tok-123"}
	out, err := runSingle(qPipe, "run", commonpipeline.StageRun, nil, qRT)
	if err != nil {
		t.Fatalf("run q: %v", err)
	}
	attrs, _ := out["attrs"].([]any)
	var hasQuery, hasCommand bool
	for _, a := range attrs {
		if a == "query" {
			hasQuery = true
		}
		if a == "command" {
			hasCommand = true
		}
	}
	if !hasQuery || hasCommand {
		t.Fatalf("query ctx must expose query and hide command, got %v", attrs)
	}
	if got, _ := qRT.lastQueryInputs["tok"].(string); got != "<secret:API_KEY>" {
		t.Fatalf("expected redacted secret in ctx.query inputs, got %q", got)
	}
	if len(qRT.lastQuerySec) != 0 {
		t.Fatalf("expected no runner secrets forwarded when secrets is omitted, got %#v", qRT.lastQuerySec)
	}

	qAllowPipe, err := script.ParseStarlark("qa.star", `pipeline(name = "qa", kind = "query")
def guard(ctx, inputs):
    return True
def run(ctx, inputs):
    return ctx.query("child-q", {}, secrets = ["token"])
`)
	if err != nil {
		t.Fatalf("parse qa: %v", err)
	}
	qaRT := newStubRuntime(qAllowPipe)
	qaRT.runnerSecrets = map[string]string{"token": "tok-123", "approval_jwt": "jwt-456"}
	if _, err := runSingle(qAllowPipe, "run", commonpipeline.StageRun, nil, qaRT); err != nil {
		t.Fatalf("run qa: %v", err)
	}
	if len(qaRT.lastQuerySec) != 1 || qaRT.lastQuerySec["token"] != "tok-123" {
		t.Fatalf("expected original token forwarded unchanged, got %#v", qaRT.lastQuerySec)
	}

	cPipe, err := script.ParseStarlark("c.star", `pipeline(name = "c", kind = "command", mode = "sync")
def guard(ctx, inputs):
    return True
def run(ctx, inputs):
    return ctx.command("child-c", {"tok": ctx.secret("API_KEY")}, secrets = ["approval_jwt"])
`)
	if err != nil {
		t.Fatalf("parse c: %v", err)
	}
	cRT := newStubRuntime(cPipe)
	cRT.runnerSecrets = map[string]string{"token": "tok-123", "approval_jwt": "jwt-456"}
	cOut, err := runSingle(cPipe, "run", commonpipeline.StageRun, nil, cRT)
	if err != nil {
		t.Fatalf("run c: %v", err)
	}
	if cOut["run_id"] != "r-sub" || cOut["status"] != "completed" {
		t.Fatalf("unexpected ctx.command result: %#v", cOut)
	}
	if len(cRT.lastCmdSec) != 1 || cRT.lastCmdSec["approval_jwt"] != "jwt-456" {
		t.Fatalf("expected only approval_jwt forwarded, got %#v", cRT.lastCmdSec)
	}

	cEmptyPipe, _ := script.ParseStarlark("ce.star", `pipeline(name = "ce", kind = "command", mode = "sync")
def guard(ctx, inputs):
    return True
def run(ctx, inputs):
    return ctx.command("child-c", {}, secrets = [])
`)
	ceRT := newStubRuntime(cEmptyPipe)
	ceRT.runnerSecrets = map[string]string{"token": "tok-123"}
	if _, err := runSingle(cEmptyPipe, "run", commonpipeline.StageRun, nil, ceRT); err != nil {
		t.Fatalf("run ce: %v", err)
	}
	if len(ceRT.lastCmdSec) != 0 {
		t.Fatalf("expected empty secrets when secrets=[], got %#v", ceRT.lastCmdSec)
	}
}
