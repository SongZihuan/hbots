// Package notify 是通知与收件箱子系统的对外入口门面，转发 [Service]、[Config] 与出站 Webhook
// 类型及错误，并提供适配 BotGate 插件的 [NewPlugin]。
//
// 依赖边界（见 .go-arch-lint.yml 与 .golangci.yml）：
//   - 根包可依赖 internal/service、internal/plugin 与 github.com/SongZihuan/hbots/contract；
//   - internal/service 与 internal/plugin 之间互不导入；
//   - 禁止导入其他平级子系统、botgate、hbots 及配置加载或 CLI 解析库。
//
// 主要入口：
//   - [NewService]：根据 [Config] 打开通知与收件箱服务；
//   - [ValidateWebhookTarget]：校验并规范化出站 Webhook 目标；
//   - [NewPlugin]：将服务实例适配为注册 notify.send、notify.pull 与后台投递循环的 [contract.Plugin]。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、主要入口与阅读顺序
//   - notify.go：对外类型与错误转发、[NewService]、[NewPlugin] 与适配器实现
package notify
