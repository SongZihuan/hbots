// Package pipeline 定义 BotGate 的流水线、阶段、运行记录、执行请求与结果、
// 调用上限及哨兵错误等共享类型与接口。
//
// 本包属于下层契约包（common/**），仅依赖 github.com/SongZihuan/hbots/contract 与 Go 标准库，
// 不依赖其他 common 子包、领域包或根包。
//
// 主要对外契约为 [Pipeline]、[Repository]、[Run]、[ExecuteRequest]、[ExecuteResult]、[Gate]
// 以及 [CallLimits] 与标准哨兵错误（如 [ErrNotFound]、[ErrGuardDenied]、[ErrCallLimitExceeded]）。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界与阅读顺序
//   - pipeline.go：[Pipeline] 定义、类型与阶段校验及只读仓储接口
//   - run.go：[Run] 运行记录、统一请求响应结构与 [Gate] 入站契约
//   - limits.go：[CallLimits] 派生调用上限常量与默认值归一化
//   - errors.go：内核与插件共享的标准哨兵错误定义
package pipeline
