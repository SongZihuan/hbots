package opsapi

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

	handler := NewHandler(Options{Auth: authSvc, Pipelines: kernel, PipelinesDir: pipesDir, Version: "test", Addr: "127.0.0.1:0", StartedAt: time.Now().UTC()})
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
	reloadPipelines = func(s PipelineStore) error {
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

	// 4. Real FSPipelineStore.Reload failure (corrupt sibling file on disk) reverts push without altering running v1,
	// and reports partial rollback failure because rollback ReloadPipelines also fails on the corrupt sibling file.
	reloadPipelines = origReload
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
	handler, kernel, pipesDir, token := setupOpsPipelineHarness(t)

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
	escapeHandler := NewHandler(Options{Auth: authSvc, Pipelines: badStore, PipelinesDir: escapeDir, Version: "test", Addr: "127.0.0.1:0", StartedAt: time.Now().UTC()})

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

func TestOpsPipelinesRollbackFailureReported(t *testing.T) {
	handler, _, pipesDir, token := setupOpsPipelineHarness(t)

	origReload := reloadPipelines
	origWrite := writePipelineFile
	origRemove := removePipelineFile
	t.Cleanup(func() {
		reloadPipelines = origReload
		writePipelineFile = origWrite
		removePipelineFile = origRemove
	})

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
	v2 := strings.Replace(string(origDisk), `"v1"`, `"v2"`, 1)

	assertNotClaimedRestored := func(t *testing.T, rec *httptest.ResponseRecorder, wantStatus, wantReloadSub, wantRollbackSub string) {
		t.Helper()
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d %s, want 500", rec.Code, rec.Body.String())
		}
		var resp commonopsapi.PipelineReloadErrorResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal response: %v (%s)", err, rec.Body.String())
		}
		if resp.RolledBack {
			t.Fatalf("rolled_back = true, want false (%+v)", resp)
		}
		if resp.RollbackStatus != wantStatus {
			t.Fatalf("rollback_status = %q, want %q (%+v)", resp.RollbackStatus, wantStatus, resp)
		}
		if !strings.Contains(resp.ReloadError, wantReloadSub) || !strings.Contains(resp.Error, wantReloadSub) {
			t.Fatalf("missing reload error %q in %+v", wantReloadSub, resp)
		}
		if !strings.Contains(resp.RollbackError, wantRollbackSub) || !strings.Contains(resp.Error, wantRollbackSub) {
			t.Fatalf("missing rollback error %q in %+v", wantRollbackSub, resp)
		}
		lowerErr := strings.ToLower(resp.Error)
		if strings.Contains(lowerErr, "rolled back") || strings.Contains(lowerErr, "restored") {
			t.Fatalf("failed rollback must not claim restored/rolled back: %q", resp.Error)
		}
	}

	// 1. Direct unit test of reloadOrRollback error unwrapping & skipping reload when disk restore fails.
	errReload := errors.New("initial reload boom")
	errRestore := errors.New("disk restore boom")
	errRollbackReload := errors.New("rollback reload boom")

	reloadCalls := 0
	reloadPipelines = func(_ PipelineStore) error {
		reloadCalls++
		return errReload
	}
	writePipelineFile = func(_, _ string, _ []byte, _ os.FileMode) error {
		return errRestore
	}
	h := &opsHandler{pipelines: &stubPipelineStore{}, pipelinesDir: pipesDir}
	gotErr := h.reloadOrRollback(origPath, origDisk, 0o644, true)
	if !errors.Is(gotErr, errReload) || !errors.Is(gotErr, errRestore) {
		t.Fatalf("reloadOrRollback did not preserve both reload and restore errors: %v", gotErr)
	}
	if reloadCalls != 1 {
		t.Fatalf("reloadPipelines called %d times when disk restore failed, want 1", reloadCalls)
	}

	reloadCalls = 0
	reloadPipelines = func(_ PipelineStore) error {
		reloadCalls++
		if reloadCalls == 1 {
			return errReload
		}
		return errRollbackReload
	}
	writePipelineFile = func(_, _ string, _ []byte, _ os.FileMode) error {
		return nil
	}
	gotErr = h.reloadOrRollback(origPath, origDisk, 0o644, true)
	if !errors.Is(gotErr, errReload) || !errors.Is(gotErr, errRollbackReload) {
		t.Fatalf("reloadOrRollback did not preserve both reload and rollback reload errors: %v", gotErr)
	}
	if reloadCalls != 2 {
		t.Fatalf("reloadPipelines called %d times when disk restore succeeded, want 2", reloadCalls)
	}

	// 2. PUT update: initial reload fails + disk restore fails -> 500 with rollback_status="failed".
	writeCount := 0
	writePipelineFile = func(dir, target string, content []byte, perm os.FileMode) error {
		writeCount++
		if writeCount == 2 {
			return errors.New("restore write denied")
		}
		return origWrite(dir, target, content, perm)
	}
	reloadPipelines = func(_ PipelineStore) error {
		return errors.New("update reload failed")
	}
	rec := doReq(http.MethodPut, "/v1/ops/pipelines/demo.echo", v2)
	assertNotClaimedRestored(t, rec, "failed", "update reload failed", "restore write denied")
	// Cleanly restore original disk file for subsequent subcases.
	if err := os.WriteFile(origPath, origDisk, 0o644); err != nil {
		t.Fatal(err)
	}

	// 3. PUT create: initial reload fails + disk remove fails -> 500 with rollback_status="failed".
	writePipelineFile = origWrite
	removePipelineFile = func(_ string) error {
		return errors.New("remove temp-created file denied")
	}
	reloadPipelines = func(_ PipelineStore) error {
		return errors.New("create reload failed")
	}
	newPipe := `pipeline(name = "demo.fresh", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    return True
def run(ctx, inputs, env):
    return {"ok": True}
`
	rec = doReq(http.MethodPut, "/v1/ops/pipelines/demo.fresh", newPipe)
	assertNotClaimedRestored(t, rec, "failed", "create reload failed", "remove temp-created file denied")
	_ = os.Remove(filepath.Join(pipesDir, "demo.fresh.star"))

	// 4. PUT update with "duplicate pipeline" reload error + rollback reload fails -> 500 (never 409) & rollback_status="partial".
	removePipelineFile = origRemove
	reloadCalls = 0
	reloadPipelines = func(_ PipelineStore) error {
		reloadCalls++
		if reloadCalls == 1 {
			return errors.New("duplicate pipeline demo.echo")
		}
		return errors.New("rollback reload still broken")
	}
	rec = doReq(http.MethodPut, "/v1/ops/pipelines/demo.echo", v2)
	assertNotClaimedRestored(t, rec, "partial", "duplicate pipeline demo.echo", "rollback reload still broken")

	// 5. DELETE: initial reload fails + disk restore fails -> 500 with rollback_status="failed".
	writePipelineFile = func(_, _ string, _ []byte, _ os.FileMode) error {
		return errors.New("delete restore write failed")
	}
	reloadPipelines = func(_ PipelineStore) error {
		return errors.New("delete reload failed")
	}
	rec = doReq(http.MethodDelete, "/v1/ops/pipelines/demo.echo", "")
	assertNotClaimedRestored(t, rec, "failed", "delete reload failed", "delete restore write failed")
	if err := os.WriteFile(origPath, origDisk, 0o644); err != nil {
		t.Fatal(err)
	}

	// 6. DELETE: initial reload fails + disk restore succeeds + rollback reload fails -> 500 with rollback_status="partial".
	writePipelineFile = origWrite
	reloadCalls = 0
	reloadPipelines = func(_ PipelineStore) error {
		reloadCalls++
		if reloadCalls == 1 {
			return errors.New("delete reload failed")
		}
		return errors.New("delete rollback reload failed")
	}
	rec = doReq(http.MethodDelete, "/v1/ops/pipelines/demo.echo", "")
	assertNotClaimedRestored(t, rec, "partial", "delete reload failed", "delete rollback reload failed")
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
	for _, badFile := range []string{"", "../a.star", `..\a.star`, "/abs/a.star", "a/b.star", "noext", "a.txt", ".hidden.star", "-legacy.star", "my pipe.star", "a..b.star"} {
		if _, err := safePipelinePath("/tmp/pipes", badFile); err == nil {
			t.Fatalf("safePipelinePath(%q) = nil, want error", badFile)
		}
	}
	for _, unusualExisting := range []string{"-legacy.star", ".hidden.star", "my pipe.star", "a..b.star", "UPPER.STAR"} {
		if p, err := safeExistingPipelinePath("/tmp/pipes", unusualExisting); err != nil || p != filepath.Join("/tmp/pipes", unusualExisting) {
			t.Fatalf("safeExistingPipelinePath(%q) = %q, %v", unusualExisting, p, err)
		}
	}
	for _, badExisting := range []string{"", ".", "..", "../a.star", `..\a.star`, "/abs/a.star", "a/b.star", `a\b.star`, "noext", "a.txt", "bad\x00.star"} {
		if _, err := safeExistingPipelinePath("/tmp/pipes", badExisting); err == nil {
			t.Fatalf("safeExistingPipelinePath(%q) = nil, want error", badExisting)
		}
	}
}
