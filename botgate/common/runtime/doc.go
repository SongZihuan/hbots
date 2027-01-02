// Package runtime 定义脚本执行与编排层之间的运行时接口、步骤注册表接口及会话工厂契约。
//
// 本包属于下层契约包（common/**），仅依赖 common/callctx、common/pipeline、
// github.com/SongZihuan/hbots/contract 与 Go 标准库，
// 不依赖任何领域包（包括具体的 runtime 或 script 实现包）或根包，也不引用 Starlark。
//
// 主要对外契约为 [Runtime]、[StageAware]、[StepRegistry]、[StepCall]、[StepResult]、
// [SubPipelineCall]、[Hooks]、[SessionOptions]、[Session] 与 [Factory]。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界与阅读顺序
//   - runtime.go：[Runtime]、[StageAware]、[StepCall]、[StepResult]、[SubPipelineCall]、[Hooks]、[SessionOptions]、[Session] 与 [Factory] 接口
//   - registry.go：[StepRegistry] 接口
package runtime
