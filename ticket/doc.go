// Package ticket 是通用审批工单子系统的对外入口门面，转发 [Service]、[Config] 与 [EventSink]，
// 并提供适配 BotGate 插件的 [NewPlugin]。
//
// 依赖边界（见 .go-arch-lint.yml 与 .golangci.yml）：
//   - 根包可依赖 internal/service、internal/plugin 与 github.com/SongZihuan/hbots/contract；
//   - internal/service 与 internal/plugin 之间互不导入；
//   - 禁止导入其他平级子系统、botgate、hbots 及配置加载或 CLI 解析库。
//
// 主要入口：
//   - [NewService]：根据 [Config] 与 [EventSink] 打开审批工单服务；
//   - [NewPlugin]：将服务实例适配为注册 ticket.* 步骤的 [contract.Plugin]。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、主要入口与阅读顺序
//   - ticket.go：对外类型转发、[NewService]、[NewPlugin] 与适配器实现
package ticket
