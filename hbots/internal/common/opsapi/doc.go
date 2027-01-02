// Package opsapi 定义 HBots Ops HTTP 控制面与管理员客户端共用的请求/响应契约。
//
// 依赖边界：
//   - 仅依赖 Go 标准库（encoding/json、time）；
//   - 不依赖 botgate、业务子系统、internal/server、internal/ops 或 internal/client。
//
// 主要入口：
//   - [SealAlgorithm]：客户端密封上传密钥时使用的算法标识；
//   - [StatusResponse]、[ErrorResponse]：控制面状态与统一错误响应；
//   - pair.go、auth.go、secret.go、pipeline.go、webhook.go：各管理域的请求/响应结构。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、主要入口与阅读顺序；
//   - opsapi.go：通用常量、状态响应与错误响应结构；
//   - pair.go：一次性管理员配对码签发与兑换结构；
//   - auth.go：用户、令牌与 OAuth 会话管理结构；
//   - secret.go：密文密钥公钥查询、写入、列举与删除结构；
//   - pipeline.go：流水线查询、校验、推送、删除与错误/回滚响应结构；
//   - webhook.go：出站通知 Webhook 管理结构。
package opsapi
