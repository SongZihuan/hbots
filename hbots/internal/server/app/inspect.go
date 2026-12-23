package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"go.starlark.net/syntax"
)

var (
	pipelineNameRE = regexp.MustCompile(`(?s)pipeline\s*\(.*?name\s*=\s*["']([^"']+)["']`)
	pipelineKindRE = regexp.MustCompile(`kind\s*=\s*["']([^"']+)["']`)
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
	name, kind := "", ""
	if m := pipelineNameRE.FindSubmatch(src); len(m) == 2 {
		name = string(m[1])
	}
	if m := pipelineKindRE.FindSubmatch(src); len(m) == 2 {
		kind = string(m[1])
	}
	if name == "" {
		name = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	}
	switch kind {
	case "query", "command", "cmd":
	default:
		return PipelineInfo{}, fmt.Errorf("流水线 %s 缺少合法类型 query/cmd", path)
	}
	if kind == "command" {
		kind = "cmd"
	}
	return PipelineInfo{Name: name, Kind: kind, Path: path}, nil
}

// LooksLikeAssembly reports whether a config file uses the hbots assembly schema.
func LooksLikeAssembly(configPath string) bool {
	cfgPath := configPath
	if info, err := os.Stat(configPath); err == nil && info.IsDir() {
		cfgPath = filepath.Join(configPath, "config.yaml")
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		return false
	}
	text := string(raw)
	return strings.Contains(text, "\nkernel:") || strings.HasPrefix(strings.TrimSpace(text), "kernel:") || strings.Contains(text, "\nauth:") || strings.Contains(text, "master_key_file")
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
