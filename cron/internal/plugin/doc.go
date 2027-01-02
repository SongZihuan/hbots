// Package plugin 将 [Provider] 适配为 BotGate 的后台定时调度与任务管理插件。
//
// 依赖边界：
//   - 仅依赖 github.com/SongZihuan/hbots/contract 与 Go 标准库；
//   - 禁止依赖 internal/service、其他平级子系统、botgate 或 hbots。
//
// 主要入口：
//   - [New]：将 [Provider] 包装为注册后台循环与 cron.* 步骤的 [contract.Plugin]；
//   - [Provider]：调度循环、状态查询、动态任务增删与触发令牌校验接口。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、主要入口与阅读顺序
//   - plugin.go：[Provider] 接口、插件注册与 cron.status/verify/register/unregister 步骤
package plugin
