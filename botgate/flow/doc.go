// Package flow 统一承担 BotGate 的流水线编排职责，覆盖同步 query/command、
// 异步前置门禁预检以及基于 go-workflows 与 SQLite（workflows.db）的持久化异步执行。
//
// 本包属于中层领域包，仅依赖 common/callctx、common/flow、common/pipeline、common/runtime、
// common/script、common/store、common/value 契约包、github.com/SongZihuan/hbots/contract、
// github.com/cschleiden/go-workflows、modernc.org/sqlite 与 Go 标准库，
// 不依赖其他领域包（如 pipeline、script、runtime、store、supervisor）或根包。
//
// 对外入口为 [Deps]、[Engine] 与 [New]，统一通过 [Engine.Run] 执行任意已校验的流水线，
// 并实现 common/flow.Engine 接口。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界与阅读顺序
//   - flow.go：[idGenerator]、[Deps]、[Engine]、[New]、[Engine.Run] 统一入口及共享的 [Engine.createRun] 与 [Engine.runStages]
//   - sync.go：同步内联编排（[syncWaitHooks]、[Engine.runSyncQuery]、[Engine.executeSyncCommand]、[Engine.runInline] 与 [runMeta]）
//   - preflight.go：异步开跑前的同步前置门禁预检（[preFlightResult]、[Engine.runPreFlightGuards] 与 [copySecrets]）
//   - async.go：持久化异步工作流初始化、阻塞式 Serve/Ready 生命周期、资源关闭、信号/取消控制、主工作流与等待钩子（[Engine.initAsync]、[Engine.markReady]、[Engine.Ready]、[Engine.Serve]、[Engine.Close]、[Engine.startAsyncRequest]、[Engine.startAsyncRun]、[Engine.SignalRun]、[Engine.CancelRun]、[singleAttemptOpts]、[Engine.runPipelineWorkflow]、[Engine.asyncSleep] 与 [Engine.asyncWaitEvent]）
//   - async_activity.go：委托给 runtime.Factory 的确定性 Activity 实现
//   - async_codec.go：[exactJSONMap] 精度保留编解码与 [workflowInput] 序列化载荷
//   - async_event_watch.go：[Engine.MatchEvent]、[Engine.HasEventWatch] 与 event_watches 表读写
package flow
