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
	spaced := "def guard (ctx, inputs, env):\n    env.auth.verify(allowed = [\"role:admin\"])\n    return True\n"
	if err := os.WriteFile(filepath.Join(dir, "spaced.star"), []byte(spaced), 0o644); err != nil {
		t.Fatal(err)
	}
	if h.pipelineVisible("spaced", "spaced.star", "bot", []string{"bot"}) {
		t.Fatal("spaced guard definition must still hide admin-only pipeline")
	}
	dynamic := "def guard(ctx, inputs, env):\n    env.auth.verify(allowed = [needed])\n    return True\n"
	if err := os.WriteFile(filepath.Join(dir, "dynamic.star"), []byte(dynamic), 0o644); err != nil {
		t.Fatal(err)
	}
	if !h.pipelineVisible("dynamic", "dynamic.star", "bot", []string{"bot"}) {
		t.Fatal("dynamic allow list should remain callable and be enforced by the gate")
	}
	later := "def guard(ctx, inputs, env):\n    env.auth.verify(allowed = [needed])\n    env.auth.verify(allowed = [\"role:admin\"])\n    return True\n"
	if err := os.WriteFile(filepath.Join(dir, "later.star"), []byte(later), 0o644); err != nil {
		t.Fatal(err)
	}
	if h.pipelineVisible("later", "later.star", "bot", []string{"bot"}) {
		t.Fatal("later static allow list must still hide the pipeline")
	}
	branch := "def guard(ctx, inputs, env):\n    if True:\n        env.auth.verify(allowed = [\"role:admin\"])\n    else:\n        env.auth.verify(allowed = [\"role:bot\"])\n    return True\n"
	if err := os.WriteFile(filepath.Join(dir, "branch.star"), []byte(branch), 0o644); err != nil {
		t.Fatal(err)
	}
	if !h.pipelineVisible("branch", "branch.star", "bot", []string{"bot"}) {
		t.Fatal("caller matching one guard branch should still see the pipeline")
	}
	commented := "def guard(ctx, inputs, env):\n    env.auth.verify(token = ctx.secret(\"runner\", \"token\"))\n    # allowed = [\"role:admin\"]\n    return True\n"
	if err := os.WriteFile(filepath.Join(dir, "commented.star"), []byte(commented), 0o644); err != nil {
		t.Fatal(err)
	}
	if !h.pipelineVisible("commented", "commented.star", "bot", []string{"bot"}) {
		t.Fatal("commented allow list must not hide the pipeline")
	}
	seq := "def guard(ctx, inputs, env):\n    env.auth.verify(role = \"admin\")\n    env.auth.verify(allowed = [\"role:ops-approver\"])\n    return True\n"
	if err := os.WriteFile(filepath.Join(dir, "seq.star"), []byte(seq), 0o644); err != nil {
		t.Fatal(err)
	}
	if h.pipelineVisible("seq", "seq.star", "admin", []string{"admin"}) {
		t.Fatal("sequential guard checks must all match")
	}
	if !h.pipelineVisible("seq", "seq.star", "lead", []string{"admin", "ops-approver"}) {
		t.Fatal("identity matching every sequential check should see the pipeline")
	}
	msg := "def guard(ctx, inputs, env):\n    env.auth.verify(role = \"admin\")\n    env.auth.verify(allowed = [\"role:ops-approver\"])\n    ctx.assert(True, \"if admin else bot\")\n    return True\n"
	if err := os.WriteFile(filepath.Join(dir, "msg.star"), []byte(msg), 0o644); err != nil {
		t.Fatal(err)
	}
	if h.pipelineVisible("msg", "msg.star", "admin", []string{"admin"}) {
		t.Fatal("message text must not turn sequential checks into alternatives")
	}
	inline := "def guard(ctx, inputs, env):\n    env.auth.verify(allowed = [\"role:admin\"]) if True else env.auth.verify(allowed = [\"role:bot\"])\n    return True\n"
	if err := os.WriteFile(filepath.Join(dir, "inline.star"), []byte(inline), 0o644); err != nil {
		t.Fatal(err)
	}
	if !h.pipelineVisible("inline", "inline.star", "bot", []string{"bot"}) {
		t.Fatal("inline conditional alternatives should keep a matching caller visible")
	}
}

func TestParseBearerTokenCaseInsensitive(t *testing.T) {
	tests := []struct {
		hdr  string
		want string
	}{
		{"Bearer tok-1", "tok-1"},
		{"bearer tok-2", "tok-2"},
		{"BEARER tok-3", "tok-3"},
		{"BeArEr\t tok-4 ", "tok-4"},
		{"Bearer", ""},
		{"bearer   ", ""},
		{"Bearertok", "Bearertok"},
	}
	for _, tc := range tests {
		if got := parseBearerToken(tc.hdr); got != tc.want {
			t.Fatalf("parseBearerToken(%q) = %q, want %q", tc.hdr, got, tc.want)
		}
	}
}
