package gateway

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"

	"github.com/SongZihuan/hbots/botgate"
)

type opsPipelineStore interface {
	ListPipelines(ctx context.Context) ([]*botgate.Pipeline, error)
	GetPipeline(ctx context.Context, name string) (*botgate.Pipeline, error)
	ReloadPipelines() error
}

var (
	reloadPipelines     = func(s opsPipelineStore) error { return s.ReloadPipelines() }
	validPipelineNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

type pipelineErrorResponse struct {
	Valid  *bool  `json:"valid,omitempty"`
	Error  string `json:"error"`
	Reason string `json:"reason,omitempty"`
	File   string `json:"file,omitempty"`
	Line   int    `json:"line,omitempty"`
	Column int    `json:"column,omitempty"`
}

func newPipeErr(file, msg string) *pipelineErrorResponse {
	return &pipelineErrorResponse{Error: msg, Reason: msg, File: file}
}

func (h *opsHandler) withPipelines(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h.pipelines == nil || strings.TrimSpace(h.pipelinesDir) == "" {
			writeOpsErr(w, http.StatusServiceUnavailable, "pipeline service unavailable")
			return
		}
		next(w, r)
	}
}

func (h *opsHandler) handleGetPipeline(w http.ResponseWriter, r *http.Request) {
	if name := r.PathValue("name"); validatePipelineName(name) != nil {
		writeOpsErr(w, http.StatusBadRequest, fmt.Sprintf("invalid pipeline name %q", name))
	} else if p, err := h.pipelines.GetPipeline(r.Context(), name); errors.Is(err, botgate.ErrNotFound) {
		writeOpsErr(w, http.StatusNotFound, "pipeline not found")
	} else if err != nil {
		writeOpsErr(w, http.StatusInternalServerError, "failed to get pipeline")
	} else {
		writeJSON(w, http.StatusOK, struct {
			*botgate.Pipeline
			Content string `json:"content"`
		}{Pipeline: p, Content: p.Script})
	}
}

func (h *opsHandler) handleCheckPipeline(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name     string `json:"name"`
		FileName string `json:"file_name"`
		Content  string `json:"content"`
	}
	if !decodeOpsJSON(w, r, &req) {
		return
	}
	fileName, errResp := "pipeline.star", (*pipelineErrorResponse)(nil)
	if req.Name != "" {
		if err := validatePipelineName(req.Name); err != nil {
			errResp = newPipeErr("", err.Error())
		}
		fileName = req.Name + ".star"
	}
	if errResp == nil && req.FileName != "" {
		if _, err := safePipelinePath(h.pipelinesDir, req.FileName); err != nil {
			errResp = newPipeErr(req.FileName, err.Error())
		}
		fileName = req.FileName
	}
	if errResp == nil {
		var parsed *botgate.Pipeline
		if parsed, errResp = validatePipelineSource(fileName, req.Name, req.Content); errResp == nil {
			writeJSON(w, http.StatusOK, map[string]any{"valid": true, "pipeline": parsed})
			return
		}
	}
	v := false
	errResp.Valid = &v
	writeJSON(w, http.StatusBadRequest, errResp)
}

func (h *opsHandler) handlePushPipeline(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var req struct {
		Content string `json:"content"`
	}
	if err := validatePipelineName(name); err != nil {
		writeOpsErr(w, http.StatusBadRequest, err.Error())
		return
	} else if !decodeOpsJSON(w, r, &req) {
		return
	}
	fileName := name + ".star"
	parsed, errResp := validatePipelineSource(fileName, name, req.Content)
	if errResp != nil {
		writeJSON(w, http.StatusBadRequest, errResp)
		return
	}
	h.pipelineMu.Lock()
	defer h.pipelineMu.Unlock()
	if existing, err := h.pipelines.GetPipeline(r.Context(), name); err == nil && existing.FileName != "" {
		fileName = existing.FileName
	}
	if targetPath, orig, perm, existed, err := h.snapshotTarget(fileName); err != nil {
		writeOpsErr(w, http.StatusInternalServerError, err.Error())
	} else if err := writeFileAtomic(h.pipelinesDir, targetPath, []byte(req.Content), perm); err != nil {
		writeOpsErr(w, http.StatusInternalServerError, "failed to write pipeline")
	} else if err := h.reloadOrRollback(targetPath, orig, perm, existed); err != nil {
		status := http.StatusInternalServerError
		if strings.Contains(err.Error(), "duplicate pipeline") {
			status = http.StatusConflict
		}
		writeOpsErr(w, status, "failed to reload pipelines; rolled back previous configuration: "+err.Error())
	} else {
		parsed.FileName = fileName
		writeJSON(w, http.StatusOK, parsed)
	}
}

func (h *opsHandler) handleDeletePipeline(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := validatePipelineName(name); err != nil {
		writeOpsErr(w, http.StatusBadRequest, err.Error())
		return
	}
	h.pipelineMu.Lock()
	defer h.pipelineMu.Unlock()
	existing, err := h.pipelines.GetPipeline(r.Context(), name)
	if errors.Is(err, botgate.ErrNotFound) {
		writeOpsErr(w, http.StatusNotFound, "pipeline not found")
		return
	} else if err != nil {
		writeOpsErr(w, http.StatusInternalServerError, "failed to get pipeline")
		return
	}
	fileName := existing.FileName
	if fileName == "" {
		fileName = name + ".star"
	}
	if targetPath, orig, perm, existed, err := h.snapshotTarget(fileName); err != nil {
		writeOpsErr(w, http.StatusInternalServerError, err.Error())
	} else if !existed {
		writeOpsErr(w, http.StatusNotFound, "pipeline file not found")
	} else if err := os.Remove(targetPath); err != nil {
		writeOpsErr(w, http.StatusInternalServerError, "failed to delete pipeline")
	} else if err := h.reloadOrRollback(targetPath, orig, perm, true); err != nil {
		writeOpsErr(w, http.StatusInternalServerError, "failed to reload pipelines after delete; restored previous configuration: "+err.Error())
	} else {
		writeJSON(w, http.StatusOK, map[string]any{"name": name, "deleted": true})
	}
}

func (h *opsHandler) snapshotTarget(fileName string) (string, []byte, os.FileMode, bool, error) {
	targetPath, err := safePipelinePath(h.pipelinesDir, fileName)
	if err != nil {
		return "", nil, 0, false, err
	}
	info, err := os.Stat(targetPath)
	if os.IsNotExist(err) {
		return targetPath, nil, 0o644, false, nil
	} else if err != nil {
		return "", nil, 0, false, err
	}
	data, err := os.ReadFile(targetPath)
	perm := info.Mode().Perm()
	if perm == 0 {
		perm = 0o644
	}
	return targetPath, data, perm, true, err
}

func (h *opsHandler) reloadOrRollback(targetPath string, orig []byte, perm os.FileMode, existed bool) error {
	err := reloadPipelines(h.pipelines)
	if err != nil {
		if existed {
			_ = writeFileAtomic(h.pipelinesDir, targetPath, orig, perm)
		} else {
			_ = os.Remove(targetPath)
		}
		_ = reloadPipelines(h.pipelines)
	}
	return err
}

func validatePipelineSource(fileName, expectedName, content string) (*botgate.Pipeline, *pipelineErrorResponse) {
	if strings.TrimSpace(content) == "" {
		return nil, newPipeErr(fileName, "pipeline content is required")
	}
	parsed, err := botgate.ValidatePipeline(fileName, content)
	if err != nil {
		return nil, parsePipelineError(fileName, err)
	}
	if err := validatePipelineName(parsed.Name); err != nil {
		return nil, newPipeErr(fileName, err.Error())
	}
	if expectedName != "" && parsed.Name != expectedName {
		return nil, newPipeErr(fileName, fmt.Sprintf("pipeline name %q does not match %q", parsed.Name, expectedName))
	}
	return parsed, nil
}

func validatePipelineName(name string) error {
	if !validPipelineNameRE.MatchString(name) || strings.Contains(name, "..") || strings.HasSuffix(name, ".") || strings.EqualFold(filepath.Ext(name), ".star") {
		return fmt.Errorf("invalid pipeline name %q", name)
	}
	return nil
}

func safePipelinePath(dir, fileName string) (string, error) {
	ext := filepath.Ext(fileName)
	if strings.TrimSpace(dir) == "" || filepath.Base(fileName) != fileName || !strings.EqualFold(ext, ".star") || validatePipelineName(strings.TrimSuffix(fileName, ext)) != nil {
		return "", fmt.Errorf("invalid pipeline file name %q", fileName)
	}
	cleanDir := filepath.Clean(dir)
	if target := filepath.Join(cleanDir, fileName); filepath.Dir(target) != cleanDir {
		return "", fmt.Errorf("pipeline path escapes pipelines directory")
	} else {
		return target, nil
	}
}

func parsePipelineError(fileName string, err error) *pipelineErrorResponse {
	resp := newPipeErr(fileName, err.Error())
	setPos := func(pos syntax.Position) {
		if pos.Line > 0 {
			resp.Line, resp.Column = int(pos.Line), int(pos.Col)
			if f := pos.Filename(); f != "" {
				resp.File = f
			}
		}
	}
	var synErr syntax.Error
	var evalErr *starlark.EvalError
	if errors.As(err, &synErr) {
		resp.Reason = synErr.Msg
		setPos(synErr.Pos)
	} else if errors.As(err, &evalErr) {
		resp.Reason = evalErr.Msg
		for i := len(evalErr.CallStack) - 1; i >= 0 && resp.Line == 0; i-- {
			setPos(evalErr.CallStack[i].Pos)
		}
	}
	return resp
}

func writeFileAtomic(dir, targetPath string, content []byte, perm os.FileMode) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".pipeline-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	if _, err = tmp.Write(content); err == nil {
		if err = tmp.Chmod(perm); err == nil {
			err = tmp.Sync()
		}
	}
	if cErr := tmp.Close(); err == nil {
		err = cErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmpPath, targetPath)
}
