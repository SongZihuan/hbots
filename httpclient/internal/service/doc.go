// Package service 实现受控出站 HTTPS 服务，提供公网地址防 SSRF 校验、路径穿越拦截、
// 延迟密钥注入与响应/错误脱敏。
//
// 依赖边界：
//   - 仅依赖 Go 标准库；
//   - 禁止依赖 contract、internal/plugin、其他平级子系统、botgate 或 hbots。
//
// 主要入口：
//   - [New]、[Service.Do]：创建并发起受控出站 HTTPS 请求；
//   - [Config]：超时时间与响应体大小上限配置；
//   - [SecretRef]、[SecretTemplate]、[SecretResolver]：出站 I/O 前延迟解析的密钥引用模型。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、主要入口与阅读顺序
//   - service.go：[Request]、[Response]、[Service] 与主请求执行流程
//   - config.go：[Config] 默认值常量与合法性校验
//   - guard.go：HTTPS 协议限制、路径穿越检查、重定向同源校验与 URL 模板护栏
//   - transport.go：公网拨号器与非公网/保留网段拦截
//   - secret.go：密钥引用收集、延迟释放与 URL/请求头/查询/请求体注入
//   - redact.go：多编码形式的密钥脱敏与 [redactedError] 错误包装
package service
