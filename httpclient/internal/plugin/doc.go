// Package plugin 将 [Provider] 适配为执行受控出站 HTTPS 请求的 BotGate 插件。
//
// 依赖边界：
//   - 仅依赖 github.com/SongZihuan/hbots/contract 与 Go 标准库；
//   - 禁止依赖 internal/service、其他平级子系统、botgate 或 hbots。
//
// 主要入口：
//   - [New]：将 [Provider] 包装为注册 http.request 步骤的 [contract.Plugin]；
//   - [Request]、[Response]、[Provider]：插件侧请求响应模型与提供者接口。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、主要入口与阅读顺序
//   - plugin.go：请求响应模型、步骤参数解析、密钥句柄校验与 http.request 执行器
package plugin
