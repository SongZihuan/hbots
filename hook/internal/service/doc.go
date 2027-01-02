// Package service 实现入站 Webhook 回调的请求头验签、SQLite 持久化去重、
// 重启后未完成事件重放以及异步流水线分发。
//
// 依赖边界：
//   - 仅依赖 Go 标准库与 modernc.org/sqlite；
//   - 禁止依赖 contract、internal/plugin、其他平级子系统、botgate 或 hbots。
//
// 主要入口：
//   - [New]、[Service.Close]：打开与关闭入站回调服务；
//   - [Service.Handler]、[Service.Replay]、[Service.Status]：HTTP 入口、未完成事件重放与端点查询。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、主要入口与阅读顺序
//   - service.go：[Service] 实现、HTTP 验签去重入库、异步分发与优雅关闭
//   - config.go：[Endpoint]、[Runner]、[SecretLookup]、[Config] 与配置校验
package service
