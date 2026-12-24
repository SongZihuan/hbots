package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	starlarkjson "go.starlark.net/lib/json"
	"go.starlark.net/starlark"
	"go.starlark.net/syntax"

	"github.com/SongZihuan/hbots/hbots/internal/server/config"
)

// PipelineInfo is a loaded workspace pipeline definition.
type PipelineInfo struct {
	Name string
	Kind string
	Path string
}

// ListPipelines reads *.star files from the assembly pipelines directory.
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
	if kind == "command" {
		kind = "cmd"
	}
	return PipelineInfo{Name: name, Kind: kind, Path: path}, nil
}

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

// LooksLikeAssembly reports whether a config file uses the hbots assembly schema.
func LooksLikeAssembly(configPath string) bool {
	cfgPath := configPath
	if info, err := os.Stat(configPath); err == nil && info.IsDir() {
		cfgPath = filepath.Join(configPath, "config.yaml")
	}
	raw, err := config.Load(map[string]any{}, config.WithFile(cfgPath), config.WithEnvPrefix(""))
	if err != nil {
		return false
	}
	_, hasEngine := raw["engine"]
	_, hasPlugins := raw["plugins"]
	return !hasEngine && !hasPlugins
}

// Check validates assembly config, key files, workspace paths, and Starlark pipelines
// without opening a listen port.
func Check(configPath string) error {
	cfg, err := Load(configPath)
	if err != nil {
		return fmt.Errorf("配置或密钥校验失败: %w", err)
	}
	if _, err := os.Stat(cfg.Kernel.PipelinesDir); err != nil {
		return fmt.Errorf("工作区流水线目录不可用: %w", err)
	}
	if _, err := ListPipelines(cfg.Kernel.PipelinesDir); err != nil {
		return err
	}
	hosted, err := New(cfg)
	if err != nil {
		return fmt.Errorf("流水线加载失败: %w", err)
	}
	return hosted.Stop(context.Background())
}
