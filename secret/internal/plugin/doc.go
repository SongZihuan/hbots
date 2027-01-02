// Package plugin 将 [Provider] 适配为 BotGate 的密钥提供者插件。
//
// 依赖边界：
//   - 仅依赖 github.com/SongZihuan/hbots/contract 与 Go 标准库；
//   - 禁止依赖 internal/service、其他平级子系统、botgate 或 hbots。
//
// 主要入口：
//   - [New]：将 [Provider] 包装为在指定命名空间下注册 SecretProvider 的 [contract.Plugin]；
//   - [Provider]：按 key 解析明文密钥的契约接口别名。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、主要入口与阅读顺序
//   - plugin.go：[Provider] 与注册 SecretProvider 的插件适配实现
package plugin
