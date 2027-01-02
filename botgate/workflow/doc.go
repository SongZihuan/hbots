// Package workflow 实现基于 go-workflows 与独立 SQLite 数据库（workflows.db）的异步持久化执行引擎，
// 支持分段执行、定时器挂起、外部事件等待与重启断点续跑。
//
// 本包属于中层领域包，仅依赖 common/callctx、common/pipeline、common/runtime、common/script、common/store、common/value 契约包、
// github.com/SongZihuan/hbots/contract、github.com/cschleiden/go-workflows、modernc.org/sqlite 与 Go 标准库，
// 不依赖其他领域包（如 pipeline、script、store、supervisor）或根包。
//
// 对外入口为 [Runner]、[RunnerDeps]、[StartRunRequest]、[NewRunner]、[SignalEvent] 与 [Event]。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界与阅读顺序
//   - workflow.go：[StartRunRequest]、[RunnerDeps]、[Runner]、[NewRunner]、[Runner.Start]、[Runner.Close]、[Runner.StartRun]、[Runner.SignalRun]、[Runner.CancelRun] 与主工作流驱动
//   - codec.go：[exactJSONMap] 精度保留编解码与 [workflowInput] 序列化载荷
//   - activity.go：[Runner.actLog]、[Runner.actGetVar]、[Runner.actRegisterEventWatch]、[Runner.actClearEventWatch]、[Runner.actUpdateRunStatus]、[Runner.actExecuteStep]、[Runner.actQueryPipeline] 与 [Runner.actCommandPipeline]
//   - bridge.go：基于 Activity、Timer 与 Signal 实现 common/runtime.Runtime 的 [workflowBridge]
//   - event_watch.go：[SignalEvent]、[Event]、[Runner.MatchEvent]、[Runner.HasEventWatch] 与 event_watches 表读写
package workflow
