package mcp

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPipelineVisibleParsesGuardQuotesAndIgnoresComments(t *testing.T) {
	dir := t.TempDir()
	h := New(nil, dir)
	src := `pipeline(name = "admin.only", kind = "command", description = "allowed = ['role:bot']")
# role = "bot"
def helper_note():
    allowed = ["role:bot"]
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"), allowed = ['role:admin'])
    return True
def run(ctx, inputs, env):
    return {}
`
	if err := os.WriteFile(filepath.Join(dir, "admin.only.star"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	if h.pipelineVisible("admin.only", "admin.only.star", "bot", []string{"bot"}) {
		t.Fatal("bot must not see admin-only command")
	}
	if !h.pipelineVisible("admin.only", "admin.only.star", "admin", []string{"admin"}) {
		t.Fatal("admin should see admin-only command")
	}
	if h.pipelineVisible("missing", "missing.star", "admin", []string{"admin"}) {
		t.Fatal("unreadable pipeline source must fail closed")
	}
}
