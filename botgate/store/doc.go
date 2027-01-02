// Package store 提供 BotGate 的 SQLite 运行记录存储（runs 表）与本地 *.star 流水线脚本目录读取实现。
// 目录读取只负责列出文件名并读取原文，不做任何脚本解析。
//
// 本包属于中层领域包，仅依赖 common/pipeline、common/store 契约包、modernc.org/sqlite 与 Go 标准库，
// 不依赖其他领域包（如 pipeline、script、runtime、flow、supervisor）或根包。
//
// 对外入口为 [SQLiteStore]、[OpenSQLite]、[PipelineDir] 与 [NewPipelineDir]。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界与阅读顺序
//   - store.go：[SQLiteStore]、[OpenSQLite]、[SQLiteStore.Close] 与建表迁移
//   - run.go：[SQLiteStore.CreateRun]、[SQLiteStore.GetRun] 与 [SQLiteStore.UpdateRunStatus]
//   - pipeline.go：[PipelineDir]、[NewPipelineDir] 与 [PipelineDir.ListSources]
package store
