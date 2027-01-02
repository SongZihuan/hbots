package opsapi

import (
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
	commonopsapi "github.com/SongZihuan/hbots/hbots/internal/common/opsapi"
)

// 流水线重载、文件写入删除接缝与合法流水线名正则。
var (
	reloadPipelines     = func(s PipelineStore) error { return s.ReloadPipelines() }
	writePipelineFile   = writeFileAtomic
	removePipelineFile  = os.Remove
	validPipelineNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

// pipelineReloadError 描述流水线重载失败及后续回滚状态。
type pipelineReloadError struct {
	ReloadErr         error
	RestoreErr        error
	RollbackReloadErr error
	Existed           bool
}

// Error 返回包含重载与回滚结果的错误描述。
func (e *pipelineReloadError) Error() string {
	switch {
	case e.RestoreErr != nil:
		action := "remove newly created file"
		if e.Existed {
			action = "revert previous file on disk"
		}
		return fmt.Sprintf("reload error (%v); rollback failed to %s (%v)", e.ReloadErr, action, e.RestoreErr)
	case e.RollbackReloadErr != nil:
		action := "newly created file removed"
		if e.Existed {
			action = "previous file reverted on disk"
		}
		return fmt.Sprintf("reload error (%v); rollback partially failed (%s, but rollback reload failed: %v)", e.ReloadErr, action, e.RollbackReloadErr)
	default:
		return e.ReloadErr.Error()
	}
}

// Unwrap 返回重载、恢复与回滚重载阶段的全部底层错误。
func (e *pipelineReloadError) Unwrap() []error {
	errs := []error{e.ReloadErr}
	if e.RestoreErr != nil {
		errs = append(errs, e.RestoreErr)
	}
	if e.RollbackReloadErr != nil {
		errs = append(errs, e.RollbackReloadErr)
	}
	return errs
}

// newPipeErr 构造统一格式的流水线错误响应载荷。
func newPipeErr(file, msg string) *commonopsapi.PipelineErrorResponse {
	return &commonopsapi.PipelineErrorResponse{Error: msg, Reason: msg, File: file}
}

// toDTOPipeline 将 BotGate 流水线对象转换为 Ops 传输对象。
func toDTOPipeline(p *botgate.Pipeline, includeContent bool) commonopsapi.Pipeline {
	if p == nil {
		return commonopsapi.Pipeline{}
	}
	dto := commonopsapi.Pipeline{
		Name:     p.Name,
		Kind:     string(p.Kind),
		Mode:     string(p.Mode),
		FileName: p.FileName,
	}
	if includeContent {
		dto.Content = p.Script
	}
	return dto
}

// withPipelines 中间件确保流水线存储与目录已装配。
func (h *opsHandler) withPipelines(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h.pipelines == nil || strings.TrimSpace(h.pipelinesDir) == "" {
			writeOpsErr(w, http.StatusServiceUnavailable, "pipeline service unavailable")
			return
		}
		next(w, r)
	}
}

// handleListPipelines 处理 GET /v1/ops/pipelines 列表查询。
func (h *opsHandler) handleListPipelines(w http.ResponseWriter, r *http.Request) {
	pipes, err := h.pipelines.ListPipelines(r.Context())
	if errors.Is(err, botgate.ErrInvalidState) {
		writeOpsErr(w, http.StatusServiceUnavailable, ServiceNotReadyMessage)
		return
	}
	if err != nil {
		writeOpsErr(w, http.StatusInternalServerError, "failed to list pipelines")
		return
	}
	out := make([]commonopsapi.Pipeline, len(pipes))
	for i, p := range pipes {
		out[i] = toDTOPipeline(p, false)
	}
	writeJSON(w, http.StatusOK, commonopsapi.PipelineListResponse{Pipelines: out})
}

// handleGetPipeline 处理 GET /v1/ops/pipelines/{name} 详情与脚本查询。
func (h *opsHandler) handleGetPipeline(w http.ResponseWriter, r *http.Request) {
	if name := r.PathValue("name"); validatePipelineName(name) != nil {
		writeOpsErr(w, http.StatusBadRequest, fmt.Sprintf("invalid pipeline name %q", name))
	} else if p, err := h.pipelines.GetPipeline(r.Context(), name); errors.Is(err, botgate.ErrInvalidState) {
		writeOpsErr(w, http.StatusServiceUnavailable, ServiceNotReadyMessage)
	} else if errors.Is(err, botgate.ErrNotFound) {
		writeOpsErr(w, http.StatusNotFound, "pipeline not found")
	} else if err != nil {
		writeOpsErr(w, http.StatusInternalServerError, "failed to get pipeline")
	} else {
		writeJSON(w, http.StatusOK, toDTOPipeline(p, true))
	}
}

// handleCheckPipeline 处理 POST /v1/ops/pipelines/check 远程校验请求。
func (h *opsHandler) handleCheckPipeline(w http.ResponseWriter, r *http.Request) {
	var req commonopsapi.CheckPipelineRequest
	if !decodeOpsJSON(w, r, &req) {
		return
	}
	fileName, errResp := "pipeline.star", (*commonopsapi.PipelineErrorResponse)(nil)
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
			writeJSON(w, http.StatusOK, commonopsapi.CheckPipelineResponse{
				Valid:    true,
				Pipeline: toDTOPipeline(parsed, false),
			})
			return
		}
	}
	v := false
	errResp.Valid = &v
	writeJSON(w, http.StatusBadRequest, errResp)
}

// handlePushPipeline 处理 PUT /v1/ops/pipelines/{name} 原子写入、热加载与失败回滚。
func (h *opsHandler) handlePushPipeline(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var req commonopsapi.PushPipelineRequest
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

	existing, err := h.pipelines.GetPipeline(r.Context(), name)
	isExisting := false
	switch {
	case err == nil:
		isExisting = true
		if existing.FileName != "" {
			fileName = existing.FileName
		}
	case errors.Is(err, botgate.ErrInvalidState):
		writeOpsErr(w, http.StatusServiceUnavailable, ServiceNotReadyMessage)
		return
	case errors.Is(err, botgate.ErrNotFound):
	default:
		writeOpsErr(w, http.StatusInternalServerError, "failed to get pipeline")
		return
	}

	// 流水线重载、文件写入删除接缝与合法流水线名正则。
var (
		targetPath string
		orig       []byte
		perm       os.FileMode = 0o644
		existed    bool
	)
	if isExisting {
		if existing.FileName != "" {
			targetPath, err = safeExistingPipelinePath(h.pipelinesDir, fileName)
		} else {
			targetPath, err = safePipelinePath(h.pipelinesDir, fileName)
		}
		if err != nil {
			writeOpsErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		orig, perm, existed, err = snapshotFile(targetPath)
		if err != nil {
			writeOpsErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	} else {
		targetPath, err = safePipelinePath(h.pipelinesDir, fileName)
		if err != nil {
			writeOpsErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		if _, err := os.Lstat(targetPath); err == nil {
			writeOpsErr(w, http.StatusConflict, fmt.Sprintf("pipeline file %q already exists", fileName))
			return
		} else if !errors.Is(err, os.ErrNotExist) {
			writeOpsErr(w, http.StatusInternalServerError, "failed to inspect pipeline target file")
			return
		}
	}

	if err := writePipelineFile(h.pipelinesDir, targetPath, []byte(req.Content), perm); err != nil {
		writeOpsErr(w, http.StatusInternalServerError, "failed to write pipeline")
		return
	}
	if err := h.reloadOrRollback(targetPath, orig, perm, existed); err != nil {
		writePipelineReloadError(w, "failed to reload pipelines", "rolled back previous configuration", true, err)
		return
	}
	parsed.FileName = fileName
	writeJSON(w, http.StatusOK, toDTOPipeline(parsed, false))
}

// handleDeletePipeline 处理 DELETE /v1/ops/pipelines/{name} 文件删除、热卸载与失败恢复。
func (h *opsHandler) handleDeletePipeline(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := validatePipelineName(name); err != nil {
		writeOpsErr(w, http.StatusBadRequest, err.Error())
		return
	}
	h.pipelineMu.Lock()
	defer h.pipelineMu.Unlock()
	existing, err := h.pipelines.GetPipeline(r.Context(), name)
	if errors.Is(err, botgate.ErrInvalidState) {
		writeOpsErr(w, http.StatusServiceUnavailable, ServiceNotReadyMessage)
		return
	} else if errors.Is(err, botgate.ErrNotFound) {
		writeOpsErr(w, http.StatusNotFound, "pipeline not found")
		return
	} else if err != nil {
		writeOpsErr(w, http.StatusInternalServerError, "failed to get pipeline")
		return
	}
	var targetPath string
	if existing.FileName != "" {
		targetPath, err = safeExistingPipelinePath(h.pipelinesDir, existing.FileName)
	} else {
		targetPath, err = safePipelinePath(h.pipelinesDir, name+".star")
	}
	if err != nil {
		writeOpsErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	orig, perm, existed, err := snapshotFile(targetPath)
	if err != nil {
		writeOpsErr(w, http.StatusInternalServerError, err.Error())
		return
	} else if !existed {
		writeOpsErr(w, http.StatusNotFound, "pipeline file not found")
		return
	}
	if err := removePipelineFile(targetPath); err != nil {
		writeOpsErr(w, http.StatusInternalServerError, "failed to delete pipeline")
		return
	}
	if err := h.reloadOrRollback(targetPath, orig, perm, true); err != nil {
		writePipelineReloadError(w, "failed to reload pipelines after delete", "restored previous configuration", false, err)
		return
	}
	writeJSON(w, http.StatusOK, commonopsapi.DeletePipelineResponse{Name: name, Deleted: true})
}

// snapshotFile 读取目标文件的原始内容与权限位以备回滚。
func snapshotFile(targetPath string) ([]byte, os.FileMode, bool, error) {
	info, err := os.Stat(targetPath)
	if os.IsNotExist(err) {
		return nil, 0o644, false, nil
	} else if err != nil {
		return nil, 0, false, err
	}
	data, err := os.ReadFile(targetPath)
	perm := info.Mode().Perm()
	if perm == 0 {
		perm = 0o644
	}
	return data, perm, true, err
}

// reloadOrRollback 触发流水线热重载，失败时恢复或删除目标文件并再次重载。
func (h *opsHandler) reloadOrRollback(targetPath string, orig []byte, perm os.FileMode, existed bool) error {
	reloadErr := reloadPipelines(h.pipelines)
	if reloadErr == nil {
		return nil
	}
	rbErr := &pipelineReloadError{
		ReloadErr: reloadErr,
		Existed:   existed,
	}
	if existed {
		rbErr.RestoreErr = writePipelineFile(h.pipelinesDir, targetPath, orig, perm)
	} else {
		rbErr.RestoreErr = removePipelineFile(targetPath)
	}
	if rbErr.RestoreErr == nil {
		rbErr.RollbackReloadErr = reloadPipelines(h.pipelines)
	}
	return rbErr
}

// writePipelineReloadError 将流水线重载及回滚状态映射为 HTTP JSON 错误响应。
func writePipelineReloadError(w http.ResponseWriter, prefix, successNotice string, allowConflict bool, err error) {
	var rbErr *pipelineReloadError
	if !errors.As(err, &rbErr) {
		writeOpsErr(w, http.StatusInternalServerError, prefix+": "+err.Error())
		return
	}
	status := http.StatusInternalServerError
	resp := commonopsapi.PipelineReloadErrorResponse{
		ReloadError: rbErr.ReloadErr.Error(),
	}
	switch {
	case rbErr.RestoreErr != nil:
		resp.RolledBack = false
		resp.RollbackStatus = "failed"
		resp.RollbackError = rbErr.RestoreErr.Error()
		resp.Error = fmt.Sprintf("%s; %s", prefix, rbErr.Error())
	case rbErr.RollbackReloadErr != nil:
		resp.RolledBack = false
		resp.RollbackStatus = "partial"
		resp.RollbackError = rbErr.RollbackReloadErr.Error()
		resp.Error = fmt.Sprintf("%s; %s", prefix, rbErr.Error())
	default:
		if allowConflict && strings.Contains(rbErr.ReloadErr.Error(), "duplicate pipeline") {
			status = http.StatusConflict
		}
		resp.RolledBack = true
		resp.RollbackStatus = "rolled_back"
		resp.Error = fmt.Sprintf("%s; %s: %s", prefix, successNotice, rbErr.ReloadErr.Error())
	}
	writeJSON(w, status, resp)
}

// validatePipelineSource 解析并校验流水线源码语法、名称格式与期望名一致性。
func validatePipelineSource(fileName, expectedName, content string) (*botgate.Pipeline, *commonopsapi.PipelineErrorResponse) {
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

// validatePipelineName 校验流水线名称合法且不包含路径穿越或 .star 后缀。
func validatePipelineName(name string) error {
	if !validPipelineNameRE.MatchString(name) || strings.Contains(name, "..") || strings.HasSuffix(name, ".") || strings.EqualFold(filepath.Ext(name), ".star") {
		return fmt.Errorf("invalid pipeline name %q", name)
	}
	return nil
}

// safePipelinePath 校验新建流水线文件名合法且位于 pipelines 目录内。
func safePipelinePath(dir, fileName string) (string, error) {
	ext := filepath.Ext(fileName)
	if !strings.EqualFold(ext, ".star") || validatePipelineName(strings.TrimSuffix(fileName, ext)) != nil {
		return "", fmt.Errorf("invalid pipeline file name %q", fileName)
	}
	return safeExistingPipelinePath(dir, fileName)
}

// safeExistingPipelinePath 确保目标 *.star 文件路径不会逃逸出 pipelines 目录。
func safeExistingPipelinePath(dir, fileName string) (string, error) {
	if strings.TrimSpace(dir) == "" || fileName == "" || fileName == "." || fileName == ".." ||
		strings.ContainsAny(fileName, "/\\\x00") || filepath.Base(fileName) != fileName ||
		!strings.EqualFold(filepath.Ext(fileName), ".star") {
		return "", fmt.Errorf("invalid pipeline file name %q", fileName)
	}
	cleanDir := filepath.Clean(dir)
	absDir, err := filepath.Abs(cleanDir)
	if err != nil {
		return "", fmt.Errorf("resolve pipelines directory: %w", err)
	}
	target := filepath.Join(cleanDir, fileName)
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return "", fmt.Errorf("resolve pipeline path: %w", err)
	}
	rel, err := filepath.Rel(absDir, absTarget)
	if err != nil || rel != fileName || filepath.Dir(absTarget) != absDir {
		return "", fmt.Errorf("pipeline path escapes pipelines directory")
	}
	return target, nil
}

// parsePipelineError 从 Starlark 语法或求值错误中提取行列号与错误原因。
func parsePipelineError(fileName string, err error) *commonopsapi.PipelineErrorResponse {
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

// writeFileAtomic 通过临时文件加原子重命名写入目标流水线文件。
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
