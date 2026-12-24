package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/auth"
	"github.com/SongZihuan/hbots/botgate"
)

func setupOpsPipelineHarness(t *testing.T) (http.Handler, *botgate.Instance, string, string) {
	t.Helper()
	dir := t.TempDir()
	pipesDir := filepath.Join(dir, "pipelines")
	if err := os.MkdirAll(pipesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	v1 := `pipeline(name = "demo.echo", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return {"version": "v1"}
`
	if err := os.WriteFile(filepath.Join(pipesDir, "demo.echo.star"), []byte(v1), 0o644); err != nil {
		t.Fatal(err)
	}

	authSvc, err := auth.NewService(auth.Config{
		DBPath:  filepath.Join(dir, "auth.db"),
		SignKey: []byte("0123456789abcdef0123456789abcdef"),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = authSvc.Close() })
	admin, err := authSvc.InitFirstAdmin("admin")
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := authSvc.IssueToken(admin.ID)
	if err != nil {
		t.Fatal(err)
	}

	kernel, err := botgate.New(botgate.Config{
		DBPath:          filepath.Join(dir, "botgate.db"),
		WorkflowsDBPath: filepath.Join(dir, "workflows.db"),
		PipelinesDir:    pipesDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = kernel.Close() })

	handler := newOpsHandler(authSvc, nil, kernel, pipesDir, "test", "127.0.0.1:0", "", time.Now().UTC())
	return handler, kernel, pipesDir, token
}

func TestOpsPipelinesReloadFailureRollback(t *testing.T) {
	handler, kernel, pipesDir, token := setupOpsPipelineHarness(t)

	doReq := func(method, path, content string) *httptest.ResponseRecorder {
		var body string
		if content != "" {
			raw, _ := json.Marshal(map[string]string{"content": content})
			body = string(raw)
		}
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	origPath := filepath.Join(pipesDir, "demo.echo.star")
	origDisk, err := os.ReadFile(origPath)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Update existing pipeline when reload fails -> rolled back on disk & runtime still serves v1.
	origReload := reloadPipelines
	t.Cleanup(func() { reloadPipelines = origReload })
	failFirst := true
	reloadPipelines = func(s opsPipelineStore) error {
		if failFirst {
			failFirst = false
			return errors.New("simulated reload failure")
		}
		return origReload(s)
	}

	v2 := strings.Replace(string(origDisk), `"v1"`, `"v2"`, 1)
	rec := doReq(http.MethodPut, "/v1/ops/pipelines/demo.echo", v2)
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "rolled back") {
		t.Fatalf("PUT with reload failure = %d %s, want 500 with rollback notice", rec.Code, rec.Body.String())
	}
	afterDisk, err := os.ReadFile(origPath)
	if err != nil || string(afterDisk) != string(origDisk) {
		t.Fatalf("disk file not rolled back: err=%v got=%q want=%q", err, string(afterDisk), string(origDisk))
	}
	res, err := kernel.Query(context.Background(), botgate.ExecuteRequest{PipelineName: "demo.echo"})
	if err != nil || res.Output["version"] != "v1" {
		t.Fatalf("runtime not preserved after push rollback: res=%+v err=%v", res, err)
	}

	// 2. Push brand-new pipeline when reload fails -> newly created file removed & not loaded.
	failFirst = true
	newPipe := `pipeline(name = "demo.new", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return {"ok": True}
`
	rec = doReq(http.MethodPut, "/v1/ops/pipelines/demo.new", newPipe)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("PUT new with reload failure = %d %s, want 500", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(pipesDir, "demo.new.star")); !os.IsNotExist(err) {
		t.Fatalf("new pipeline file was not removed on rollback: %v", err)
	}
	if _, err := kernel.GetPipeline(context.Background(), "demo.new"); !errors.Is(err, botgate.ErrNotFound) {
		t.Fatalf("new pipeline should not exist in kernel after rollback: %v", err)
	}

	// 3. Delete existing pipeline when reload fails -> deleted file restored & runtime still serves v1.
	failFirst = true
	rec = doReq(http.MethodDelete, "/v1/ops/pipelines/demo.echo", "")
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "restored") {
		t.Fatalf("DELETE with reload failure = %d %s, want 500 with restore notice", rec.Code, rec.Body.String())
	}
	restoredDisk, err := os.ReadFile(origPath)
	if err != nil || string(restoredDisk) != string(origDisk) {
		t.Fatalf("deleted file not restored on rollback: err=%v got=%q", err, string(restoredDisk))
	}
	res, err = kernel.Query(context.Background(), botgate.ExecuteRequest{PipelineName: "demo.echo"})
	if err != nil || res.Output["version"] != "v1" {
		t.Fatalf("runtime not preserved after delete rollback: res=%+v err=%v", res, err)
	}

	// 4. Real FSPipelineStore.Reload failure (corrupt sibling file on disk) rolls back push without altering running v1.
	reloadPipelines = origReload
	corruptPath := filepath.Join(pipesDir, "broken.star")
	if err := os.WriteFile(corruptPath, []byte("def broken(:"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec = doReq(http.MethodPut, "/v1/ops/pipelines/demo.echo", v2)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("PUT with real reload failure = %d %s, want 500", rec.Code, rec.Body.String())
	}
	afterRealRollback, err := os.ReadFile(origPath)
	if err != nil || string(afterRealRollback) != string(origDisk) {
		t.Fatalf("disk not rolled back on real reload failure: err=%v got=%q", err, string(afterRealRollback))
	}
	res, err = kernel.Query(context.Background(), botgate.ExecuteRequest{PipelineName: "demo.echo"})
	if err != nil || res.Output["version"] != "v1" {
		t.Fatalf("runtime corrupted after real reload failure: res=%+v err=%v", res, err)
	}
	_ = os.Remove(corruptPath)
}

func TestValidatePipelineNameAndSafePath(t *testing.T) {
	for _, valid := range []string{"a", "auth.me", "pipeline.list", "my-pipe_01", "v1.2.3"} {
		if err := validatePipelineName(valid); err != nil {
			t.Fatalf("validatePipelineName(%q) = %v, want nil", valid, err)
		}
		if p, err := safePipelinePath("/tmp/pipes", valid+".star"); err != nil || p != filepath.Join("/tmp/pipes", valid+".star") {
			t.Fatalf("safePipelinePath(%q) = %q, %v", valid, p, err)
		}
	}
	for _, invalid := range []string{
		"", ".", "..", "../evil", `..\evil`, "/etc/passwd", `C:\evil`,
		"sub/pipe", `sub\pipe`, "a..b", ".hidden", "-dash", "trail.",
		"foo.star", "foo.STAR", "has space", "bad\x00name", strings.Repeat("a", 129),
	} {
		if err := validatePipelineName(invalid); err == nil {
			t.Fatalf("validatePipelineName(%q) = nil, want error", invalid)
		}
	}
	for _, badFile := range []string{"", "../a.star", `..\a.star`, "/abs/a.star", "a/b.star", "noext", "a.txt", ".hidden.star", "a..b.star"} {
		if _, err := safePipelinePath("/tmp/pipes", badFile); err == nil {
			t.Fatalf("safePipelinePath(%q) = nil, want error", badFile)
		}
	}
}
