// Package callctx 提供挂在 context.Context 上的调用预算跟踪工具，
// 支持预算创建、收紧、派生、快照与从快照恢复，防止子流水线与步骤递归失控。
//
// 本包属于下层契约包（common/**），仅依赖 common/pipeline 与 Go 标准库，
// 不依赖任何领域包或根包。
//
// 调用方通过 [New] 创建根 [Budget]，用 [WithBudget] 与 [FromContext] 在 context 上传递，
// 通过 [Derive] 派生子预算；跨越异步工作流边界时使用 [Budget.Snapshot] 与 [FromSnapshot] 传递 [Snapshot]。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界与阅读顺序
//   - callctx.go：[Snapshot]、[Budget]、[New]、[FromSnapshot]、[Budget.Tighten]、[Budget.Derive]、[WithBudget]、[FromContext] 与 [Derive]
package callctx
