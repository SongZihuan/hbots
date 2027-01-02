// Package script 实现基于 go.starlark.net 的 Starlark 语言层，
// 负责流水线脚本解析、单个阶段函数加载调用、Starlark 与 Go 值转换以及 ctx/env 语言对象包装。
//
// 本包属于中层领域包，仅依赖 common/pipeline、common/runtime、common/script 契约包、
// github.com/SongZihuan/hbots/contract、go.starlark.net 及 Go 标准库，
// 不依赖其他领域包（如 pipeline、runtime、store、workflow、supervisor）或根包，也不包含阶段循环或门禁规则。
//
// 对外入口为 [Engine]、[NewEngine]、[ParseStarlark] 与 [RunStarlarkStage]。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界与阅读顺序
//   - script.go：[Engine]、[NewEngine] 及对 common/script.Engine 接口方法的实现
//   - parser.go：[ParseStarlark] 流水线声明解析与 [extractStagesFromAST] 阶段顺序校验
//   - executor.go：[RunStarlarkStage] 加载脚本并调用单个阶段函数
//   - star_ctx.go：[starCtx] 宿主原语对象、[starSecretRef]/[starSecretTemplate] 不透明密钥值与 [unpackSubPipelineArgs]
//   - star_env.go：[starEnv] 插件入口对象与 [starNamespace] 动态命名空间代理
//   - convert.go：[kwargsToMap]、[starlarkToGo]、[goToStarlark]、[jsonNumberToStarlark] 与 [parseExactJSONBigInt] 值转换辅助
package script
