// Package script 定义脚本解析与单阶段执行接口，
// 使 pipeline、workflow 与调度层无需直接依赖具体的 Starlark 实现包。
//
// 本包属于下层契约包（common/**），仅依赖 common/pipeline、common/runtime 与 Go 标准库，
// 不依赖任何领域包（包括具体的 script 实现包）或根包。
//
// 主要对外接口与类型为 [Parser]、[StageResult] 与 [Engine]。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界与阅读顺序
//   - script.go：[Parser]、[StageResult] 与 [Engine] 接口
package script
