// Package plugin 将 [Provider] 适配为 BotGate 的审批工单插件。
//
// 依赖边界：
//   - 仅依赖 github.com/SongZihuan/hbots/contract 与 Go 标准库；
//   - 禁止依赖 internal/service、其他平级子系统、botgate 或 hbots。
//
// 主要入口：
//   - [New]：将 [Provider] 包装为注册 ticket.create/get/list/approve/reject 的 [contract.Plugin]；
//   - [Record]、[Provider]：插件侧工单投影与生命周期提供者接口。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、主要入口与阅读顺序
//   - plugin.go：[Record]、[Provider] 与 ticket.* 步骤执行器实现
package plugin
