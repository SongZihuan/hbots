package store

import "context"

// PipelineSource 表示一条尚未解析的流水线脚本源文件（仅包含文件名与原文）。
type PipelineSource struct {
	FileName string
	Source   string
}

// PipelineSourceStore 定义列出并读取流水线脚本原文的存储接口，实现方不负责脚本解析。
// 当脚本源位置不存在或未配置时，ListSources 应返回包装了 ErrSourceNotFound 的错误；
// 当脚本源存在但没有脚本文件时，应返回空切片与 nil 错误。
type PipelineSourceStore interface {
	ListSources(ctx context.Context) ([]PipelineSource, error)
}
