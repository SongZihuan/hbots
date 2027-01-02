// Package botgate 是 BotGate 编排微内核的对外嵌入门面，提供内核装配、流水线查询与校验、
// 同步与异步调度及生命周期管理入口。
//
// 本包按三层结构组织依赖（见 .go-arch-lint.yml）：
//   - 上层（根包 botgate）：对外门面、装配、命令/查询调度、内置步骤与插件挂载；
//     可依赖领域包与 common/** 下的契约包。
//   - 中层（领域包）：pipeline、script、runtime、flow、supervisor、store；
//     各领域包之间互不导入，只允许依赖 common/** 契约包（及 contract 与各自底层库），不导入根包。
//   - 下层（契约包）：common/callctx、common/flow、common/pipeline、common/runtime、common/script、common/store、common/value；
//     仅允许契约包之间互相依赖，不导入领域包或根包。
//
// 另见 .golangci.yml 的 depguard 规则：botgate 全包禁止导入平级子系统、hbots 装配模块
// 以及配置加载或 CLI 解析库。
//
// 宿主通过 [New] 传入 [Config] 与可选的 [Option]（如 [WithPlugin]）装配 [Instance]，
// 再调用 [Instance.Run] 启动持久化工作流 Worker 与后台任务；[Instance.Close] 负责优雅停止与资源释放。
// 对外暴露 [Instance.Command]、[Instance.Query]、[Instance.ListPipelines]、[Instance.GetPipeline]、
// [Instance.ReloadPipelines]、[Instance.AddBackground]、[Instance.Ready] 与 [ValidatePipeline] 等入口。
//
// 推荐阅读顺序：
//   - doc.go：包职责、三层依赖规则与阅读顺序
//   - botgate.go：[Instance] 定义、[New] 装配、[Option]/[WithPlugin]、[ValidatePipeline] 与 Run/Close 生命周期
//   - config.go：[Config]、[CallLimits]、[Unlimited]、[DefaultMaxDepth]、[DefaultMaxCalls] 与 [Config.Validate]
//   - dispatch.go：[dispatcher]、[newDispatcher]、[dispatcherDeps] 调度实现，以及 [ExecuteRequest]、[ExecuteResult]、[Pipeline]、[RunStatus] 与哨兵错误别名
//   - plugin_mount.go：[registrar] 插件挂载器、[newBuiltinSteps] 与 [logExecutor]、[sysListPipelinesExecutor]、[sysEmitEventExecutor] 内置步骤
package botgate
