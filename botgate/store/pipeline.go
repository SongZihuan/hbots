package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	commonstore "github.com/SongZihuan/hbots/botgate/common/store"
)

// PipelineDir 从本地目录列出并读取 *.star 流水线脚本原文，实现 common/store.PipelineSourceStore 接口。
// 它仅负责文件 I/O，不包含任何脚本解析逻辑。
type PipelineDir struct {
	dir string
}

var _ commonstore.PipelineSourceStore = (*PipelineDir)(nil)

// NewPipelineDir 创建指向 dir 的本地流水线脚本目录读取器。
func NewPipelineDir(dir string) *PipelineDir {
	return &PipelineDir{dir: dir}
}

// ListSources 列出 dir 下全部顶层 *.star 文件并读取其原文内容。
// dir 为空或目录不存在时返回包装了 common/store.ErrSourceNotFound 的错误；
// 目录存在但没有 *.star 文件时返回空切片和 nil 错误。
func (d *PipelineDir) ListSources(_ context.Context) ([]commonstore.PipelineSource, error) {
	if d.dir == "" {
		return nil, fmt.Errorf("%w: empty pipelines dir", commonstore.ErrSourceNotFound)
	}
	entries, err := os.ReadDir(d.dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: %s", commonstore.ErrSourceNotFound, d.dir)
		}
		return nil, fmt.Errorf("read pipelines dir: %w", err)
	}

	sources := make([]commonstore.PipelineSource, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if strings.ToLower(filepath.Ext(e.Name())) != ".star" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(d.dir, e.Name()))
		if err != nil {
			return nil, err
		}
		sources = append(sources, commonstore.PipelineSource{
			FileName: e.Name(),
			Source:   string(data),
		})
	}
	return sources, nil
}
