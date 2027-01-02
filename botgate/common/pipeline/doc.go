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
//   - pipeline.go：[Pipeline]、[PipelineKind]、[ExecutionMode]、[StageKind]、[PipelineStage]、[StepSpec]、[Pipeline.EffectiveStages]、[Pipeline.LeadingGuardCount] 与 [Repository] 接口
//   - run.go：[Run]、[RunStatus]、[ExecuteRequest]、[ExecuteResult] 与 [Gate] 接口
//   - limits.go：[CallLimits]、[Unlimited]、[DefaultMaxDepth]、[DefaultMaxCalls] 与 [CallLimits.Normalize]
//   - errors.go：[ErrUnauthorized]、[ErrForbidden]、[ErrNotFound]、[ErrInvalidState]、[ErrInvalidKind]、[ErrNotImplemented]、[ErrCallLimitExceeded] 与 [ErrGuardDenied]
package pipeline
