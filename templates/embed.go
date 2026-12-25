// Package templates embeds official HBots pipeline templates into the binary.
package templates

import (
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

//go:embed github-pr-triage/pipelines/*.star
var embeddedFS embed.FS

// File represents an embedded pipeline script file.
type File struct {
	Name    string
	Content []byte
}

// Template describes an embedded official pipeline template.
type Template struct {
	Name            string
	Description     string
	RequiredSecrets []string
	embedDir        string
}

var registry = []Template{
	{
		Name:            "github-pr-triage",
		Description:     "GitHub PR 自动分流、低风险自动合并与高风险人工审批合并",
		RequiredSecrets: []string{"github_token"},
		embedDir:        "github-pr-triage/pipelines",
	},
}

func cloneTemplate(t Template) Template {
	t.RequiredSecrets = slices.Clone(t.RequiredSecrets)
	return t
}

// List returns metadata for all built-in templates.
func List() []Template {
	out := make([]Template, len(registry))
	for i, t := range registry {
		out[i] = cloneTemplate(t)
	}
	return out
}

// Names returns the names of all built-in templates.
func Names() []string {
	out := make([]string, len(registry))
	for i, t := range registry {
		out[i] = t.Name
	}
	return out
}

// Get looks up a built-in template by name.
func Get(name string) (Template, error) {
	trimmed := strings.TrimSpace(name)
	for _, t := range registry {
		if t.Name == trimmed {
			return cloneTemplate(t), nil
		}
	}
	return Template{}, fmt.Errorf("未知模板 %q，可用模板：%s", trimmed, strings.Join(Names(), ", "))
}

// Files returns all embedded .star files belonging to the template in sorted order.
func (t Template) Files() ([]File, error) {
	entries, err := fs.ReadDir(embeddedFS, t.embedDir)
	if err != nil {
		return nil, fmt.Errorf("读取内置模板 %q 失败：%w", t.Name, err)
	}
	files := make([]File, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.EqualFold(filepath.Ext(e.Name()), ".star") {
			continue
		}
		data, err := fs.ReadFile(embeddedFS, t.embedDir+"/"+e.Name())
		if err != nil {
			return nil, fmt.Errorf("读取内置模板文件 %s/%s 失败：%w", t.Name, e.Name(), err)
		}
		files = append(files, File{Name: e.Name(), Content: data})
	}
	return files, nil
}

func (t Template) preflightExport(dir string, force bool) (string, []File, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return "", nil, fmt.Errorf("目标目录不能为空")
	}
	files, err := t.Files()
	if err != nil {
		return "", nil, err
	}
	info, err := os.Stat(dir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return "", nil, fmt.Errorf("检查目标目录 %s 失败：%w", dir, err)
		}
		return dir, files, nil
	}
	if !info.IsDir() {
		return "", nil, fmt.Errorf("目标路径 %s 不是目录", dir)
	}
	var conflicts []string
	for _, f := range files {
		target := filepath.Join(dir, f.Name)
		linfo, lerr := os.Lstat(target)
		if lerr != nil {
			if !errors.Is(lerr, os.ErrNotExist) {
				return "", nil, fmt.Errorf("检查目标文件 %s 失败：%w", target, lerr)
			}
			continue
		}
		if linfo.IsDir() {
			return "", nil, fmt.Errorf("目标路径 %s 已存在且为目录，无法写入同名文件", target)
		}
		if !force {
			conflicts = append(conflicts, f.Name)
		}
	}
	if len(conflicts) > 0 {
		return "", nil, fmt.Errorf("目标目录 %s 已存在同名流水线文件（%s），未写入任何文件；如需覆盖请传入 --force", dir, strings.Join(conflicts, ", "))
	}
	return dir, files, nil
}

// CheckExport validates that exporting the template into dir will succeed without writing anything.
func (t Template) CheckExport(dir string, force bool) error {
	_, _, err := t.preflightExport(dir, force)
	return err
}

// Export writes all embedded .star files into dir after full conflict preflight.
func (t Template) Export(dir string, force bool) ([]string, error) {
	dir, files, err := t.preflightExport(dir, force)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("创建目标目录 %s 失败：%w", dir, err)
	}
	written := make([]string, 0, len(files))
	for _, f := range files {
		target := filepath.Join(dir, f.Name)
		if err := os.WriteFile(target, f.Content, 0o644); err != nil {
			return written, fmt.Errorf("写入模板文件 %s 失败：%w", target, err)
		}
		written = append(written, f.Name)
	}
	return written, nil
}
