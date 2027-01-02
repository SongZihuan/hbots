// Package flow 定义同步与异步统一编排引擎的契约接口与事件类型，
// 使根包与插件挂载层无需直接依赖具体的 flow 实现包。
//
// 本包属于下层契约包（common/**），仅依赖 common/pipeline 与 Go 标准库，
// 不依赖任何领域包（包括具体的 flow 实现包）或根包。
//
// 主要对外契约为 [SignalEvent]、[Event]、[RunRequest] 与 [Engine]。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界与阅读顺序
//   - flow.go：[SignalEvent]、[Event]、[RunRequest] 与 [Engine] 接口（含 Serve/Ready 生命周期）
package flow
