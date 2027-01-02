package opsapi_test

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
	commonopsapi "github.com/SongZihuan/hbots/hbots/internal/common/opsapi"
	"github.com/SongZihuan/hbots/hbots/internal/server/opsapi"
)

func setupOpsPipelineHarness(t *testing.T) (http.Handler, *botgate.Instance, string, string, *auth.Service) {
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
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- kernel.Serve(ctx) }()
	select {
	case <-kernel.Ready():
	case err := <-done:
		cancel()
		t.Fatalf("kernel.Serve exited before Ready: %v", err)
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("timed out waiting for kernel Ready")
	}
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("kernel.Serve: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Errorf("kernel.Serve did not exit after cancel")
		}
	})

	handler := opsapi.NewHandler(opsapi.Options{Auth: authSvc, Pipelines: kernel, PipelinesDir: pipesDir, Version: "test", Addr: "127.0.0.1:0", StartedAt: time.Now().UTC()})
	return handler, kernel, pipesDir, token, authSvc
}

type failReloadPipelineStore struct {
	opsapi.PipelineStore
	fail bool
}

func (s *failReloadPipelineStore) ReloadPipelines() error {
	if s.fail {
		s.fail = false
		return errors.New("simulated reload failure")
	}
	return s.PipelineStore.ReloadPipelines()
}

func TestOpsPipelinesReloadFailureRollback(t *testing.T) {
	_, kernel, pipesDir, token, authSvc := setupOpsPipelineHarness(t)
	reloads := &failReloadPipelineStore{PipelineStore: kernel, fail: true}
	handler := opsapi.NewHandler(opsapi.Options{Auth: authSvc, Pipelines: reloads, PipelinesDir: pipesDir, Version: "test", Addr: "127.0.0.1:0", StartedAt: time.Now().UTC()})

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
	reloads.fail = true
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
	reloads.fail = true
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

	// 4. Real FSPipelineStore.Reload failure (corrupt sibling file on disk) reverts push without altering running v1,
	// and reports partial rollback failure because rollback ReloadPipelines also fails on the corrupt sibling file.
	corruptPath := filepath.Join(pipesDir, "broken.star")
	if err := os.WriteFile(corruptPath, []byte("def broken(:"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec = doReq(http.MethodPut, "/v1/ops/pipelines/demo.echo", v2)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("PUT with real reload failure = %d %s, want 500", rec.Code, rec.Body.String())
	}
	var partialResp commonopsapi.PipelineReloadErrorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &partialResp); err != nil {
		t.Fatalf("decode real reload failure body: %v (%s)", err, rec.Body.String())
	}
	if partialResp.RolledBack || partialResp.RollbackStatus != "partial" || !strings.Contains(partialResp.RollbackError, "broken.star") {
		t.Fatalf("unexpected real reload failure response: %+v", partialResp)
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

func TestOpsPipelinesCreateConflictOnExistingFile(t *testing.T) {
	handler, kernel, pipesDir, token, _ := setupOpsPipelineHarness(t)

	doPut := func(name, content string) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(map[string]string{"content": content})
		req := httptest.NewRequest(http.MethodPut, "/v1/ops/pipelines/"+name, strings.NewReader(string(raw)))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// 1. Existing regular file demo.target.star defines another pipeline ("demo.other").
	otherContent := `pipeline(name = "demo.other", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return {"owner": "other"}
`
	targetFile := filepath.Join(pipesDir, "demo.target.star")
	if err := os.WriteFile(targetFile, []byte(otherContent), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := kernel.ReloadPipelines(); err != nil {
		t.Fatalf("ReloadPipelines: %v", err)
	}

	newTargetContent := `pipeline(name = "demo.target", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return {"owner": "target"}
`
	rec := doPut("demo.target", newTargetContent)
	if rec.Code != http.StatusConflict {
		t.Fatalf("PUT colliding with existing file = %d %s, want 409", rec.Code, rec.Body.String())
	}
	gotDisk, err := os.ReadFile(targetFile)
	if err != nil || string(gotDisk) != otherContent {
		t.Fatalf("existing file was overwritten: err=%v got=%q", err, string(gotDisk))
	}
	if _, err := kernel.GetPipeline(context.Background(), "demo.target"); !errors.Is(err, botgate.ErrNotFound) {
		t.Fatalf("colliding pipeline should not be loaded: %v", err)
	}
	res, err := kernel.Query(context.Background(), botgate.ExecuteRequest{PipelineName: "demo.other"})
	if err != nil || res.Output["owner"] != "other" {
		t.Fatalf("existing pipeline demo.other broken: res=%+v err=%v", res, err)
	}

	// 2. Existing valid symlink at <name>.star must also return 409 without overwriting target.
	externalTarget := filepath.Join(t.TempDir(), "linked.star")
	linkedContent := `pipeline(name = "demo.linked", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return {"owner": "linked"}
`
	if err := os.WriteFile(externalTarget, []byte(linkedContent), 0o644); err != nil {
		t.Fatal(err)
	}
	symlinkPath := filepath.Join(pipesDir, "demo.symlink.star")
	if err := os.Symlink(externalTarget, symlinkPath); err != nil {
		t.Fatal(err)
	}
	symlinkNewContent := strings.Replace(newTargetContent, `"demo.target"`, `"demo.symlink"`, 1)
	rec = doPut("demo.symlink", symlinkNewContent)
	if rec.Code != http.StatusConflict {
		t.Fatalf("PUT colliding with existing symlink = %d %s, want 409", rec.Code, rec.Body.String())
	}
	info, err := os.Lstat(symlinkPath)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("existing symlink was modified or removed: err=%v mode=%v", err, info)
	}
	gotExternal, err := os.ReadFile(externalTarget)
	if err != nil || string(gotExternal) != linkedContent {
		t.Fatalf("symlink target was modified: err=%v got=%q", err, string(gotExternal))
	}

	// 3. Existing dangling symlink at <name>.star must also return 409 without overwriting or removing it.
	danglingPath := filepath.Join(pipesDir, "demo.dangling.star")
	if err := os.Symlink(filepath.Join(t.TempDir(), "does-not-exist.star"), danglingPath); err != nil {
		t.Fatal(err)
	}
	danglingNewContent := strings.Replace(newTargetContent, `"demo.target"`, `"demo.dangling"`, 1)
	rec = doPut("demo.dangling", danglingNewContent)
	if rec.Code != http.StatusConflict {
		t.Fatalf("PUT colliding with dangling symlink = %d %s, want 409", rec.Code, rec.Body.String())
	}
	info, err = os.Lstat(danglingPath)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("dangling symlink was modified or removed: err=%v mode=%v", err, info)
	}
}

type stubPipelineStore struct {
	pipelines map[string]*botgate.Pipeline
	reloadErr error
}

func (s *stubPipelineStore) ListPipelines(_ context.Context) ([]*botgate.Pipeline, error) {
	out := make([]*botgate.Pipeline, 0, len(s.pipelines))
	for _, p := range s.pipelines {
		out = append(out, p)
	}
	return out, nil
}

func (s *stubPipelineStore) GetPipeline(_ context.Context, name string) (*botgate.Pipeline, error) {
	if p, ok := s.pipelines[name]; ok {
		return p, nil
	}
	return nil, botgate.ErrNotFound
}

func (s *stubPipelineStore) ReloadPipelines() error {
	return s.reloadErr
}

func TestOpsPipelinesUnusualExistingFilenames(t *testing.T) {
	handler, kernel, pipesDir, token, _ := setupOpsPipelineHarness(t)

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

	cases := []struct {
		name     string
		fileName string
	}{
		{name: "demo.legacy", fileName: "-legacy.star"},
		{name: "demo.hidden", fileName: ".hidden.star"},
		{name: "demo.spaced", fileName: "my pipe.star"},
	}

	makeScript := func(name, ver string) string {
		return `pipeline(name = "` + name + `", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return {"version": "` + ver + `"}
`
	}

	for _, tc := range cases {
		if err := os.WriteFile(filepath.Join(pipesDir, tc.fileName), []byte(makeScript(tc.name, "v1")), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := kernel.ReloadPipelines(); err != nil {
		t.Fatalf("ReloadPipelines: %v", err)
	}

	for _, tc := range cases {
		// GET returns unusual file_name.
		getRec := doReq(http.MethodGet, "/v1/ops/pipelines/"+tc.name, "")
		if getRec.Code != http.StatusOK || !strings.Contains(getRec.Body.String(), tc.fileName) {
			t.Fatalf("GET %s = %d %s, want 200 with %q", tc.name, getRec.Code, getRec.Body.String(), tc.fileName)
		}

		// PUT updates the existing unusual file in-place without creating <name>.star.
		v2 := makeScript(tc.name, "v2")
		putRec := doReq(http.MethodPut, "/v1/ops/pipelines/"+tc.name, v2)
		if putRec.Code != http.StatusOK {
			t.Fatalf("PUT %s (%s) = %d %s, want 200", tc.name, tc.fileName, putRec.Code, putRec.Body.String())
		}
		if _, err := os.Stat(filepath.Join(pipesDir, tc.name+".star")); !os.IsNotExist(err) {
			t.Fatalf("PUT %s should update %q in place, not create %s.star", tc.name, tc.fileName, tc.name)
		}
		diskBytes, err := os.ReadFile(filepath.Join(pipesDir, tc.fileName))
		if err != nil || string(diskBytes) != v2 {
			t.Fatalf("disk file %q not updated: err=%v got=%q", tc.fileName, err, string(diskBytes))
		}
		res, err := kernel.Query(context.Background(), botgate.ExecuteRequest{PipelineName: tc.name})
		if err != nil || res.Output["version"] != "v2" {
			t.Fatalf("runtime not updated for %s: res=%+v err=%v", tc.name, res, err)
		}

		// DELETE removes the existing unusual file and unloads it from kernel.
		delRec := doReq(http.MethodDelete, "/v1/ops/pipelines/"+tc.name, "")
		if delRec.Code != http.StatusOK || !strings.Contains(delRec.Body.String(), `"deleted":true`) {
			t.Fatalf("DELETE %s (%s) = %d %s, want 200", tc.name, tc.fileName, delRec.Code, delRec.Body.String())
		}
		if _, err := os.Lstat(filepath.Join(pipesDir, tc.fileName)); !os.IsNotExist(err) {
			t.Fatalf("DELETE %s did not remove %q: %v", tc.name, tc.fileName, err)
		}
		if _, err := kernel.GetPipeline(context.Background(), tc.name); !errors.Is(err, botgate.ErrNotFound) {
			t.Fatalf("pipeline %s still loaded after DELETE: %v", tc.name, err)
		}
	}

	// Defense-in-depth: an existing pipeline whose FileName escapes pipelinesDir is still rejected on PUT and DELETE.
	baseDir := t.TempDir()
	escapeDir := filepath.Join(baseDir, "pipelines")
	if err := os.MkdirAll(escapeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(baseDir, "escape.star")
	if err := os.WriteFile(outsideFile, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	authSvc, err := auth.NewService(auth.Config{
		DBPath:  filepath.Join(baseDir, "auth.db"),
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
	escapeToken, _, err := authSvc.IssueToken(admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	badStore := &stubPipelineStore{
		pipelines: map[string]*botgate.Pipeline{
			"demo.escape": {Name: "demo.escape", FileName: "../escape.star"},
		},
	}
	escapeHandler := opsapi.NewHandler(opsapi.Options{Auth: authSvc, Pipelines: badStore, PipelinesDir: escapeDir, Version: "test", Addr: "127.0.0.1:0", StartedAt: time.Now().UTC()})

	raw, _ := json.Marshal(map[string]string{"content": makeScript("demo.escape", "v2")})
	putEscReq := httptest.NewRequest(http.MethodPut, "/v1/ops/pipelines/demo.escape", strings.NewReader(string(raw)))
	putEscReq.Header.Set("Authorization", "Bearer "+escapeToken)
	putEscReq.Header.Set("Content-Type", "application/json")
	putEscRec := httptest.NewRecorder()
	escapeHandler.ServeHTTP(putEscRec, putEscReq)
	if putEscRec.Code != http.StatusInternalServerError {
		t.Fatalf("PUT with escaping FileName = %d %s, want 500", putEscRec.Code, putEscRec.Body.String())
	}

	delEscReq := httptest.NewRequest(http.MethodDelete, "/v1/ops/pipelines/demo.escape", nil)
	delEscReq.Header.Set("Authorization", "Bearer "+escapeToken)
	delEscRec := httptest.NewRecorder()
	escapeHandler.ServeHTTP(delEscRec, delEscReq)
	if delEscRec.Code != http.StatusInternalServerError {
		t.Fatalf("DELETE with escaping FileName = %d %s, want 500", delEscRec.Code, delEscRec.Body.String())
	}
	if got, err := os.ReadFile(outsideFile); err != nil || string(got) != "keep" {
		t.Fatalf("outside file was modified or removed: err=%v got=%q", err, string(got))
	}
}

func TestOpsPipelineValidationThroughCheckEndpoint(t *testing.T) {
	handler, _, _, token, _ := setupOpsPipelineHarness(t)
	makeScript := func(name string) string {
		return `pipeline(name = "` + name + `", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return {}
`
	}
	check := func(payload map[string]string) *httptest.ResponseRecorder {
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		return doOpsHandlerReq(t, handler, http.MethodPost, "/v1/ops/pipelines/check", token, string(raw))
	}

	for _, valid := range []string{"a", "auth.me", "pipeline.list", "my-pipe_01", "v1.2.3"} {
		rec := check(map[string]string{"name": valid, "content": makeScript(valid)})
		if rec.Code != http.StatusOK {
			t.Errorf("valid name %q: status = %d body=%s, want 200", valid, rec.Code, rec.Body.String())
		}
	}
	for _, invalid := range []string{
		".", "..", "../evil", `..\evil`, "/etc/passwd", `C:\evil`,
		"sub/pipe", `sub\pipe`, "a..b", ".hidden", "-dash", "trail.",
		"foo.star", "foo.STAR", "has space", "bad\x00name", strings.Repeat("a", 129),
	} {
		rec := check(map[string]string{"name": invalid, "content": makeScript("demo.valid")})
		if rec.Code != http.StatusBadRequest {
			t.Errorf("invalid name %q: status = %d body=%s, want 400", invalid, rec.Code, rec.Body.String())
		}
	}

	for _, valid := range []string{"a.star", "auth.me.star", "my-pipe_01.star", "v1.2.3.star", "UPPER.STAR"} {
		rec := check(map[string]string{"file_name": valid, "content": makeScript("demo.valid")})
		if rec.Code != http.StatusOK {
			t.Errorf("valid file name %q: status = %d body=%s, want 200", valid, rec.Code, rec.Body.String())
		}
	}
	for _, invalid := range []string{"../a.star", `..\a.star`, "/abs/a.star", "a/b.star", "noext", "a.txt", ".hidden.star", "-legacy.star", "my pipe.star", "a..b.star"} {
		rec := check(map[string]string{"file_name": invalid, "content": makeScript("demo.valid")})
		if rec.Code != http.StatusBadRequest {
			t.Errorf("invalid file name %q: status = %d body=%s, want 400", invalid, rec.Code, rec.Body.String())
		}
	}
}
