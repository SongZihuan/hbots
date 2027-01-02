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

// embeddedFS 保存随二进制打包的官方流水线模板脚本文件。
//
//go:embed github-pr-triage/pipelines/*.star
var embeddedFS embed.FS

// registry 注册全部内置官方流水线模板的元数据。
var registry = []Template{
	{
		Name:            "github-pr-triage",
		Description:     "GitHub PR 自动分流、低风险自动合并与高风险人工审批合并",
		RequiredSecrets: []string{"github_token"},
		embedDir:        "github-pr-triage/pipelines",
	},
}

// cloneTemplate 复制模板元数据并克隆必需密钥切片，防止调用方修改全局注册表。
func cloneTemplate(t Template) Template {
	t.RequiredSecrets = slices.Clone(t.RequiredSecrets)
	return t
}

// Files 按排序顺序返回该模板包含的全部内嵌 .star 脚本文件。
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

// preflightExport 校验目标目录与同名文件冲突，不执行任何写入操作。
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

// CheckExport 校验将模板导出到 dir 是否会成功，不写入任何文件。
func (t Template) CheckExport(dir string, force bool) error {
	_, _, err := t.preflightExport(dir, force)
	return err
}

// Export 在完成完整冲突预检后，将全部内嵌 .star 文件写入 dir。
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
