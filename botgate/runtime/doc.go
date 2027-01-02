// Package runtime 实现同步与异步编排共用的运行时会话、阶段门禁收紧规则与步骤注册表，
// 将脚本执行与具体的日志、变量、密钥、步骤调用、子流水线调用及编排方注入的等待能力连接起来。
//
// 本包属于中层领域包，仅依赖 common/callctx、common/pipeline、common/runtime、common/value 契约包、
// github.com/SongZihuan/hbots/contract 及 Go 标准库，
// 不依赖其他领域包（如 pipeline、script、workflow、store、supervisor）、根包或 Starlark。
//
// 对外入口为 [Deps]、[Factory]、[NewFactory]、[Session]、[ForStage]、[Registry] 与 [NewRegistry]。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界与阅读顺序
//   - runtime.go：[Deps]、[Factory]、[NewFactory]、[Factory.SetGate]、[Factory.NewSession]、[Factory.ForStage] 及日志/变量/步骤/子流水线执行实现
//   - session.go：[Session] 实现及同步/异步共享的钩子委托、变量与密钥作用域管理
//   - stage.go：[ForStage] 与 [stageRuntime] 门禁阶段只读同步收紧及 sys.stage 暴露
//   - registry.go：[Registry]、[NewRegistry] 及步骤执行器注册与能力过滤查询
package runtime
