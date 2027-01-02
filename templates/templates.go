package templates

import (
	"fmt"
	"strings"
)

// File 表示一个内嵌的流水线脚本文件。
type File struct {
	Name    string
	Content []byte
}

// Template 描述一个内嵌的官方流水线模板。
type Template struct {
	Name            string
	Description     string
	RequiredSecrets []string
	embedDir        string
}

// List 返回全部内置模板的元数据副本。
func List() []Template {
	out := make([]Template, len(registry))
	for i, t := range registry {
		out[i] = cloneTemplate(t)
	}
	return out
}

// Names 返回全部内置模板的名称列表。
func Names() []string {
	out := make([]string, len(registry))
	for i, t := range registry {
		out[i] = t.Name
	}
	return out
}

// Get 按名称查找内置模板。
func Get(name string) (Template, error) {
	trimmed := strings.TrimSpace(name)
	for _, t := range registry {
		if t.Name == trimmed {
			return cloneTemplate(t), nil
		}
	}
	return Template{}, fmt.Errorf("未知模板 %q，可用模板：%s", trimmed, strings.Join(Names(), ", "))
}
