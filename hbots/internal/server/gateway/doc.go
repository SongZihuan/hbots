// Package gateway 提供 BotGate 对外执行面 HTTP 处理器，覆盖 /healthz、/v1/command、
// /v1/query、/mcp、OAuth 路由以及可选的 /v1/hooks/ 回调路由。
//
// 依赖边界：
//   - 只返回 http.Handler，不自行监听端口；
//   - 可依赖 botgate、auth、oauth、mcp 以及 internal/common/gateapi；
//   - 禁止依赖 internal/server/app 与 internal/server/opsapi。
//
// 主要入口：
//   - [NewHandler]：根据 [Options] 装配执行面 HTTP 处理器；
//   - [RequireReady]：在内核未就绪时统一返回 503 与「服务未就绪」的中间件；
//   - [ServiceNotReadyMessage]：未就绪错误文案常量。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、主要入口与阅读顺序；
//   - gateway.go：[Options]、[NewHandler]、[RequireReady] 与各执行面路由装配；
//   - httpapi.go：/v1/command 与 /v1/query 的请求认证、签名上下文交换与错误映射；
//   - httpapi_test.go：外部测试，覆盖就绪门禁、Bearer 解析、签名边界、大整数精度与路由隔离。
package gateway
