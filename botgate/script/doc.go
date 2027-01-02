// Package script 实现基于 go.starlark.net 的 Starlark 语言层，
// 负责流水线脚本解析、单个阶段函数加载调用、Starlark 与 Go 值转换以及 ctx/env 语言对象包装。
//
// 本包属于中层领域包，仅依赖 common/pipeline、common/runtime、common/script 契约包、
// github.com/SongZihuan/hbots/contract、go.starlark.net 及 Go 标准库，
// 不依赖其他领域包（如 pipeline、runtime、store、flow）或根包，也不包含阶段循环或门禁规则。
//
// 对外入口为 [Engine]、[NewEngine]、[ParseStarlark] 与 [RunStarlarkStage]。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界与阅读顺序
//   - script.go：[Engine] 定义与脚本解析、单阶段执行接口转发
//   - parser.go：顶层 pipeline 声明解析与阶段函数交替顺序校验
//   - executor.go：加载脚本并调用单个阶段函数，返回门禁判定或脱敏输出
//   - star_ctx.go：向脚本暴露 [starCtx] 宿主原语及不透明密钥引用包装
//   - star_env.go：向脚本暴露 [starEnv] 插件入口与动态命名空间代理
//   - convert.go：Starlark 与 Go 值互转及 JSON 大整数精度保留
package script
