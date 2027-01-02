// Package gateway 实现访问 HBots 服务端 BotGate 执行面 HTTP 接口（/v1/command、
// /v1/query、/healthz）的底层协议客户端，供上层 approval 与 client/app 复用。
//
// 依赖边界：
//   - 仅依赖 Go 标准库与 internal/common/gateapi；
//   - 禁止依赖 botgate、业务子系统、internal/server 或 internal/ops。
//
// 主要入口：
//   - [New]：根据 [Config] 构造 [*Client]；
//   - [Client.Command]、[Client.Query]、[Client.Healthz]：发送执行面请求并返回 [*Response]；
//   - [APIError]：服务端返回 HTTP >= 400 时携带状态码与原始响应体的错误类型。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、主要入口与阅读顺序；
//   - gateway.go：[*Client]、[Response]、[APIError] 与底层 HTTP JSON 请求实现；
//   - gateway_test.go：外部测试，覆盖请求构造、令牌头、响应解码与 APIError 保留。
package gateway
