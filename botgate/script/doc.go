// Package script 实现基于 go.starlark.net 的 Starlark 脚本引擎与步骤注册表，
// 提供脚本解析、阶段门禁执行、同步内联执行与前置预检能力。
//
// 本包属于中层领域包，仅依赖 common/callctx、common/pipeline、common/script、common/value 契约包、
// github.com/SongZihuan/hbots/contract、go.starlark.net 及 Go 标准库，
// 不依赖其他领域包（如 pipeline、store、workflow、supervisor）或根包。
//
// 对外入口为 [Engine]、[NewEngine]、[Registry]、[NewRegistry]、[ParseStarlark]、
// [RunStarlark]、[RunStarlarkStages] 与 [LeadingGuardCount]。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界与阅读顺序
//   - script.go：[Engine]、[NewEngine]、[Engine.SetGate] 及对 common/script.Engine 接口方法的委托实现
//   - registry.go：[Registry]、[NewRegistry]、[Registry.Register]、[Registry.Get]、[Registry.GetAllowed]、[Registry.Types] 与 [Registry.AllowedTypes]
//   - parser.go：[ParseStarlark] 流水线声明解析、[extractStagesFromAST] 阶段顺序校验与 [LeadingGuardCount]
//   - executor.go：[RunStarlark]、[RunStarlarkStages] 阶段调度执行与 [stageBridge] 门禁收紧包装
//   - sync_bridge.go：[Engine.newBridge] 与同步执行、前置预检使用的 [syncBridge]
//   - star_ctx.go：[starCtx] 宿主原语对象、[starSecretRef]/[starSecretTemplate] 不透明密钥值与 [unpackSubPipelineArgs]
//   - star_env.go：[starEnv] 插件入口对象与 [starNamespace] 动态命名空间代理
//   - convert.go：[kwargsToMap]、[starlarkToGo]、[goToStarlark]、[jsonNumberToStarlark] 与 [parseExactJSONBigInt] 值转换辅助
package script
