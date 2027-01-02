// Package plugin 将 [Provider] 适配为 BotGate 的入站 Webhook 状态查询插件。
//
// 依赖边界：
//   - 仅依赖 github.com/SongZihuan/hbots/contract 与 Go 标准库；
//   - 禁止依赖 internal/service、其他平级子系统、botgate 或 hbots。
//
// 主要入口：
//   - [New]：将 [Provider] 包装为注册 hook.status 只读步骤的 [contract.Plugin]；
//   - [Provider]：返回已配置回调端点列表的接口。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、主要入口与阅读顺序
//   - plugin.go：[Provider] 与 hook.status 步骤实现
package plugin
