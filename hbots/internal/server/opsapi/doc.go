// Package opsapi 提供服务端远程运维 HTTP 处理器，覆盖 /v1/ops/pair 以及受管理员令牌保护的
// /v1/ops/* 管理接口（状态、用户、令牌、OAuth 授权与会话、密钥、流水线与出站 Webhook）。
//
// 依赖边界：
//   - 只返回 http.Handler，不自行监听端口；
//   - 可依赖 auth、secret、notify、botgate 与 internal/common/opsapi；
//   - 禁止依赖 internal/server/app 与 internal/server/gateway。
//
// 主要入口：
//   - [NewHandler]：根据 [Options] 装配 /v1/ops/* HTTP 处理器；
//   - [NewPairManager]：创建仅存内存的一次性管理员配对码管理器；
//   - [ServiceNotReadyMessage]：内核未就绪时返回的统一错误文案。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、主要入口与阅读顺序；
//   - opsapi.go：[Options]、[PipelineStore]、[NewHandler] 与状态/用户/令牌/OAuth/密钥路由；
//   - pair.go：[PairManager] 及其本机签发（HandleControlIssue）与远程兑换（HandleOpsRedeem）；
//   - pipelines.go：流水线查询、校验、原子写入热加载与失败回滚逻辑；
//   - webhooks.go：出站通知 Webhook 的 CRUD 与测试投递路由。
package opsapi
