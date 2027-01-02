package app

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	starlarkjson "go.starlark.net/lib/json"
	"go.starlark.net/starlark"
	"go.starlark.net/syntax"

	"github.com/SongZihuan/hbots/botgate"
	"github.com/SongZihuan/hbots/hbots/internal/server/config"
)

// PipelineInfo 描述从工作区流水线目录解析出的流水线声明信息。
type PipelineInfo struct {
	Name string
	Kind string
	Path string
}

// ListPipelines 读取流水线目录下的所有 *.star 文件并解析其名称与类型。
func ListPipelines(dir string) ([]PipelineInfo, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("流水线目录不可读: %w", err)
	}
	var out []PipelineInfo
	for _, entry := range entries {
		if entry.IsDir() || strings.ToLower(filepath.Ext(entry.Name())) != ".star" {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		info, err := inspectPipeline(path)
		if err != nil {
			return nil, err
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// inspectPipeline 解析并校验单个 *.star 文件的语法及 pipeline() 声明。
func inspectPipeline(path string) (PipelineInfo, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return PipelineInfo{}, fmt.Errorf("脚本不可读 %s: %w", path, err)
	}
	if _, err := (&syntax.FileOptions{}).Parse(path, string(src), 0); err != nil {
		return PipelineInfo{}, fmt.Errorf("starlark 语法错误 %s: %w", path, err)
	}
	name, kind, err := pipelineDecl(path, string(src))
	if err != nil {
		return PipelineInfo{}, fmt.Errorf("%s: %w", path, err)
	}
	return PipelineInfo{Name: name, Kind: kind, Path: path}, nil
}

// pipelineDecl 执行 Starlark 文件的顶层声明以提取流水线名称与类型。
func pipelineDecl(path, src string) (string, string, error) {
	var name, kind string
	pipelineFn := starlark.NewBuiltin("pipeline", func(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		var n, k string
		if err := starlark.UnpackArgs("pipeline", args, kwargs, "name", &n, "kind", &k, "mode?", new(string), "description?", new(string), "inputs?", new(starlark.Value), "max_depth?", new(starlark.Value), "max_calls?", new(starlark.Value)); err != nil {
			return nil, err
		}
		name, kind = n, k
		return starlark.None, nil
	})
	thread := &starlark.Thread{Name: "inspect:" + path, Print: func(*starlark.Thread, string) {}}
	if _, err := starlark.ExecFileOptions(&syntax.FileOptions{}, thread, path, src, starlark.StringDict{"pipeline": pipelineFn, "json": starlarkjson.Module}); err != nil {
		return "", "", err
	}
	if name == "" {
		return "", "", fmt.Errorf("缺少 pipeline name")
	}
	if kind != "query" && kind != "command" {
		return "", "", fmt.Errorf("流水线类型必须是 query 或 command")
	}
	return name, kind, nil
}

// Check 离线校验服务端配置、密钥、工作区路径与 Starlark 流水线，不打开监听端口。
func Check(configPath string) error {
	cfg, err := config.LoadFile(configPath)
	if err != nil {
		return fmt.Errorf("配置或密钥校验失败: %w", err)
	}
	if err := botgate.ValidatePipelineDir(cfg.Kernel.PipelinesDir); err != nil {
		return fmt.Errorf("流水线校验失败: %w", err)
	}
	hosted, err := New(cfg)
	if err != nil {
		return fmt.Errorf("流水线加载失败: %w", err)
	}
	return hosted.Close()
}
