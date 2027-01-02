// Package plugin 将 [Provider] 适配为 BotGate 的通知投递与收件箱拉取插件。
//
// 依赖边界：
//   - 仅依赖 github.com/SongZihuan/hbots/contract 与 Go 标准库；
//   - 禁止依赖 internal/service、其他平级子系统、botgate 或 hbots。
//
// 主要入口：
//   - [New]：将 [Provider] 包装为注册 notify.send、notify.pull 与后台循环的 [contract.Plugin]；
//   - [Provider]：通知发送、收件箱查询与后台投递提供者接口。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、主要入口与阅读顺序
//   - plugin.go：[Provider] 接口、插件注册与 notify.send/notify.pull 步骤实现
package plugin
