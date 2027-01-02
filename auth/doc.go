// Package auth 是身份认证与授权子系统的对外入口门面，转发 [Service] 与 OAuth 相关类型，
// 并提供将服务实例适配为 BotGate 插件的 [NewPlugin]。
//
// 依赖边界（见 .go-arch-lint.yml 与 .golangci.yml）：
//   - 根包可依赖 internal/service、internal/plugin 与 github.com/SongZihuan/hbots/contract；
//   - internal/service 与 internal/plugin 之间互不导入；
//   - 禁止导入其他平级子系统、botgate、hbots 及配置加载或 CLI 解析库。
//
// 主要入口：
//   - [NewService]：根据 [Config] 打开身份服务；
//   - [NewPlugin]、[WithOAuth]：将身份服务适配为 [contract.Plugin] 并可选启用 OAuth 令牌校验。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、主要入口与阅读顺序
//   - auth.go：对外类型与常量转发、[NewService]、[NewPlugin] 及内部适配器
package auth
