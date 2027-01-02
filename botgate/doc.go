// Package botgate 是 BotGate 编排微内核的对外嵌入门面，提供内核装配、流水线查询与校验、
// 命令/查询入口及生命周期管理。
//
// 本包按三层结构组织依赖（见 .go-arch-lint.yml）：
//   - 上层（根包 botgate）：对外门面、装配、内置步骤与插件挂载；
//     可依赖领域包与 common/** 下的契约包。
//   - 中层（领域包）：pipeline、script、runtime、flow、store；
//     各领域包之间互不导入，只允许依赖 common/** 契约包（及 contract 与各自底层库），不导入根包。
//   - 下层（契约包）：common/callctx、common/flow、common/pipeline、common/runtime、common/script、common/store、common/value；
//     仅允许契约包之间互相依赖，不导入领域包或根包。
//
// 另见 .golangci.yml 的 depguard 规则：botgate 全包禁止导入平级子系统、hbots 装配模块
// 以及配置加载或 CLI 解析库。
//
// 宿主通过 [New] 传入 [Config] 与可选的 [Option]（如 [WithPlugin]）构造 [Instance]（纯内存无副作用，仅保存插件列表，不调用插件 Register），
// 再调用阻塞式的 [Instance.Serve] 挂载插件、打开数据库、加载流水线、启动持久化工作流 Worker 与后台任务，
// 并关闭 [Instance.Ready] 通道；同一实例仅允许调用一次 [Instance.Serve]，退出前（含提前失败或取消路径）会统一释放全部插件与内核资源。
// 在 [Instance.Serve] 就绪前或返回后调用 [Instance.Command]、[Instance.Query]、[Instance.ListPipelines]、
// [Instance.GetPipeline]、[Instance.ReloadPipelines] 将返回 [ErrInvalidState]；[ValidatePipeline] 与 [ValidatePipelineDir] 为纯函数，可随时调用。
// 对外还暴露 [Instance.AddBackground]（仅在 Serve 前生效）。
// 后台任务与异步编排引擎由 github.com/thejerf/suture/v4 托管：后台任务出错或 panic 时按 suture 默认策略重启并退避；
// 任务返回 suture.ErrTerminateSupervisorTree（或包装它）时整个 Serve 终止并返回该错误；
// 任务返回 nil 或 suture.ErrDoNotRestart（或包装它）时该任务正常完成且不再重启。
//
// 推荐阅读顺序：
//   - doc.go：包职责、三层依赖规则与阅读顺序
//   - botgate.go：对外类型与哨兵错误导出、[Option]/[WithPlugin]、[Instance] 定义、[New] 纯构造、[ValidatePipeline] 与 [ValidatePipelineDir]
//   - call.go：[Instance.Command]、[Instance.Query]、[Instance.ListPipelines]、[Instance.GetPipeline]、[Instance.ReloadPipelines] 与调用校验/预算辅助
//   - serve.go：生命周期状态常量、suture 服务适配器（[flowService]/[bgService]）、[backgroundTask]、[trackedBackgroundTask]、[drainUnstartedBackgrounds]、[Instance.AddBackground]、[Instance.Ready] 与 [Instance.Serve]
//   - config.go：[Config]、[CallLimits]、[Unlimited]、[DefaultMaxDepth]、[DefaultMaxCalls] 与 [Config.Validate]
//   - plugin_mount.go：[registrar] 插件挂载器、[newBuiltinSteps] 与 [logExecutor]、[sysListPipelinesExecutor]、[sysEmitEventExecutor] 内置步骤
package botgate
