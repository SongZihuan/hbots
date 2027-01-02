// Package secret 是加密密钥库子系统的对外入口门面，转发 [Service]、[Resolver] 与 [Config]，
// 提供客户端加密密封函数 [Seal] 及适配 BotGate 插件的 [NewPlugin]。
//
// 依赖边界（见 .go-arch-lint.yml 与 .golangci.yml）：
//   - 根包可依赖 internal/service、internal/plugin 与 github.com/SongZihuan/hbots/contract；
//   - internal/service 与 internal/plugin 之间互不导入；
//   - 禁止导入其他平级子系统、botgate、hbots 及配置加载或 CLI 解析库。
//
// 主要入口：
//   - [NewService]：根据 [Config] 打开加密密钥库服务；
//   - [Seal]：使用服务端公钥将明文密封为 X25519 + HKDF-SHA256 + AES-256-GCM 密文；
//   - [NewPlugin]：将服务实例适配为 [contract.Plugin]。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、主要入口与阅读顺序
//   - secret.go：对外类型转发、[NewService]、[Seal] 与 [NewPlugin]
package secret
