// Package runtime 实现同步与异步编排共用的运行时会话、阶段门禁收紧规则与步骤注册表，
// 将脚本执行与具体的日志、变量、密钥、步骤调用、子流水线调用及编排方注入的等待能力连接起来。
//
// 本包属于中层领域包，仅依赖 common/callctx、common/pipeline、common/runtime、common/value 契约包、
// github.com/SongZihuan/hbots/contract 及 Go 标准库，
// 不依赖其他领域包（如 pipeline、script、flow、store）、根包或 Starlark。
//
// 对外入口为 [Deps]、[Factory]、[NewFactory]、[Session]、[ForStage]、[Registry] 与 [NewRegistry]。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界与阅读顺序
//   - runtime.go：[Factory] 定义与日志、变量、步骤及子流水线的执行实现
//   - session.go：[Session] 会话实现，管理运行作用域变量密钥、预算派生与钩子委托
//   - stage.go：[ForStage] 阶段包装器，门禁阶段强制收紧为只读同步并注入阶段名
//   - registry.go：[Registry] 步骤执行器注册与按流水线能力过滤查询
package runtime
