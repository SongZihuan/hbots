// Package plugin 将 [Provider] 适配为 BotGate 的 [contract.Plugin]，
// 向流水线注册令牌校验、当前身份查询与受限签发步骤。
//
// 依赖边界：
//   - 仅依赖 github.com/SongZihuan/hbots/contract 与 Go 标准库；
//   - 禁止依赖 internal/service、其他平级子系统、botgate 或 hbots。
//
// 主要入口：
//   - [New]：将 [Provider] 包装为插件实例；
//   - [Provider]、[SignedContextVerifier]、[SignedContextExpectVerifier]、[BoundTokenIssuer]：适配接口。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、主要入口与阅读顺序
//   - plugin.go：[Identity]、适配接口及 auth.verify、auth.me、auth.sign 步骤实现
package plugin
