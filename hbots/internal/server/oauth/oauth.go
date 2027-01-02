package oauth

// 本包按职责拆分为以下文件：
//   - origin.go：请求外部来源推导与 WWW-Authenticate 质询头；
//   - metadata.go：RFC 9728 / RFC 8414 元数据端点；
//   - dcr.go：RFC 7591 动态客户端注册；
//   - cimd.go：Client ID Metadata Document 安全解析与缓存；
//   - authorize.go：用户授权页面与授权码签发；
//   - token.go：令牌兑换、刷新轮换与吊销端点。
