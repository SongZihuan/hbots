// Package httpclient 是受控出站 HTTPS 子系统的对外入口门面，转发 [Service] 与 [Config]，
// 并提供适配 BotGate 插件的 [NewPlugin]。
//
// 依赖边界（见 .go-arch-lint.yml 与 .golangci.yml）：
//   - 根包可依赖 internal/service、internal/plugin 与 github.com/SongZihuan/hbots/contract；
//   - internal/service 与 internal/plugin 之间互不导入；
//   - 禁止导入其他平级子系统、botgate、hbots 及配置加载或 CLI 解析库。
//
// 主要入口：
//   - [NewService]：构造受控出站 HTTPS 服务；
//   - [NewPlugin]：将服务实例适配为注册 http.request 步骤的 [contract.Plugin]。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、主要入口与阅读顺序
//   - httpclient.go：对外类型转发、[NewService]、[NewPlugin] 与模板转换适配
package httpclient
