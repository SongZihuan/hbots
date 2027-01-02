// Package store 定义运行记录持久化与流水线脚本原文读取的存储契约接口。
//
// 本包属于下层契约包（common/**），仅依赖 common/pipeline 与 Go 标准库，
// 不依赖任何领域包（包括具体的 store 实现包）或根包。
//
// 主要对外契约为 [RunStore]、[PipelineSourceStore]、[PipelineSource] 与 [ErrSourceNotFound]。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界与阅读顺序
//   - store.go：脚本源不存在时的哨兵错误 [ErrSourceNotFound]
//   - run.go：[RunStore] 运行记录持久化读写接口
//   - pipeline.go：[PipelineSourceStore] 流水线脚本原文读取接口与源文件结构
package store
