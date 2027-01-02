// Package client 实现访问服务端 /v1/ops/* 远程管理接口的 HTTP 客户端，
// 使用服务端公钥在客户端完成密钥密封加密，不发送明文密钥。
//
// 依赖边界：
//   - 仅依赖 Go 标准库、internal/common/opsapi 与 secret（仅用于 Seal 密封加密）；
//   - 禁止依赖 botgate、internal/server 或 internal/client。
//
// 主要入口：
//   - [New]：构造 [*Client]；
//   - [Client.Pair]、[Client.Status]：配对码兑换与服务端状态查询；
//   - 用户/令牌/OAuth/密钥/流水线/Webhook 全量远端管理方法。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、主要入口与阅读顺序；
//   - client.go：[*Client] 实现、密钥客户端密封上传与中文 API 错误映射；
//   - client_test.go：外部测试，覆盖 URL 校验、密钥密封不落明文与错误格式化。
package client
