// Package service 实现带路由分发的通知与收件箱服务，以及支持加密存储、目标路由与指数退避重试的
// 出站 Webhook（含 Telegram Bot 格式）异步投递引擎。
//
// 依赖边界：
//   - 仅依赖 Go 标准库、modernc.org/sqlite、github.com/cenkalti/backoff/v5 与 standard-webhooks；
//   - 禁止依赖 contract、internal/plugin、其他平级子系统、botgate 或 hbots。
//
// 主要入口：
//   - [Open]、[Service.Close]：打开与关闭 SQLite 通知服务；
//   - [Service.Notify]、[Service.Send]、[Service.Run]：入箱分发与后台 Webhook 投递循环；
//   - [Service.SaveWebhook]、[Service.ListWebhooks]、[Service.TestWebhook]：持久化出站 Webhook 管理。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、主要入口与阅读顺序
//   - service.go：[Service] 定义、[Open]/[Service.Close]、消息路由与入队唤醒
//   - config.go：[Config]、[WebhookConfig] 配置结构与校验规则
//   - types.go：[RoleResolver]、[Message]、[Item]、[ListQuery] 与 [WebhookFailure]
//   - actions.go：通知消息携带的可执行按钮 [Action] 校验与编解码
//   - store.go：SQLite inbox/webhooks 建表、收件箱查询、已读标记与批量插入
//   - webhook.go：后台消费循环、指数退避重试与 HTTP/Standard Webhooks 投递
//   - webhook_store.go：持久化 Webhook 的 HKDF/AES-GCM 加密存储、CRUD 与目标匹配
//   - webhook_url.go：Webhook URL 中 {secret} 占位符校验、展开与错误脱敏
//   - telegram.go：Telegram Bot 消息格式归一化、键盘校验与请求体构造
package service
