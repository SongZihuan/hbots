package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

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
	file, err := (&syntax.FileOptions{}).Parse(path, string(src), 0)
	if err != nil {
		return PipelineInfo{}, fmt.Errorf("starlark 语法错误 %s: %w", path, err)
	}
	name, kind, err := pipelineDecl(file)
	if err != nil {
		return PipelineInfo{}, fmt.Errorf("%s: %w", path, err)
	}
	if kind == "command" {
		kind = "cmd"
	}
	return PipelineInfo{Name: name, Kind: kind, Path: path}, nil
}

func pipelineDecl(file *syntax.File) (string, string, error) {
	for _, stmt := range file.Stmts {
		expr, ok := stmt.(*syntax.ExprStmt)
		if !ok {
			continue
		}
		call, ok := expr.X.(*syntax.CallExpr)
		if !ok {
			continue
		}
		ident, ok := call.Fn.(*syntax.Ident)
		if !ok || ident.Name != "pipeline" {
			continue
		}
		name, kind := "", ""
		pos := 0
		for _, arg := range call.Args {
			if bin, ok := arg.(*syntax.BinaryExpr); ok && bin.Op == syntax.EQ {
				key, _ := bin.X.(*syntax.Ident)
				val := stringLit(bin.Y)
				if key == nil {
					continue
				}
				switch key.Name {
				case "name":
					name = val
				case "kind":
					kind = val
				}
				continue
			}
			switch pos {
			case 0:
				name = stringLit(arg)
			case 1:
				kind = stringLit(arg)
			}
			pos++
		}
		if name == "" {
			return "", "", fmt.Errorf("缺少 pipeline name")
		}
		if kind != "query" && kind != "command" {
			return "", "", fmt.Errorf("流水线类型必须是 query 或 command")
		}
		return name, kind, nil
	}
	return "", "", fmt.Errorf("缺少顶层 pipeline(...) 声明")
}

func stringLit(expr syntax.Expr) string {
	lit, ok := expr.(*syntax.Literal)
	if !ok || lit.Token != syntax.STRING {
		return ""
	}
	s, _ := lit.Value.(string)
	return s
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
