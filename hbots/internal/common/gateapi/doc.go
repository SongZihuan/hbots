// Package gateapi 定义 HBots 对外执行面 HTTP API（/v1/command、/v1/query、/healthz）
// 的共享请求与响应契约，供服务端 gateway 与用户端 client/gateway 共用。
//
// 依赖边界：
//   - 仅依赖 Go 标准库；
//   - 不依赖 botgate、业务子系统、internal/server、internal/ops 或 internal/client。
//
// 主要入口：
//   - [ExecuteRequest]：POST /v1/command 与 POST /v1/query 的统一请求体；
//   - [ExecuteResponse]：执行流水线后的响应体；
//   - [HealthResponse]：GET /healthz 的健康状态响应体；
//   - [ErrorResponse]：统一错误响应体。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、主要入口与阅读顺序；
//   - gateapi.go：执行面请求、响应与健康检查 DTO 定义。
package gateapi
