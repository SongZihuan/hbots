// Package oauth 为 /mcp 端点提供 OAuth 2.1 授权服务器实现，包括请求来源推导、
// RFC 9728/RFC 8414 元数据端点、动态客户端注册（DCR）、CIMD 元数据文档解析、
// 授权确认页与 PKCE 令牌签发/轮换/吊销端点。
//
// 依赖边界（见 .go-arch-lint.yml 与 .golangci.yml）：
//   - 仅依赖 github.com/SongZihuan/hbots/auth 与 Go 标准库；
//   - 禁止依赖 botgate、其他业务子系统、internal/server/app、internal/server/opsapi 或 internal/client。
//
// 主要入口：
//   - [RequestOrigin]、[WWWAuthenticate]：推导外部访问来源并生成 WWW-Authenticate 质询头；
//   - [RegisterMetadataRoutes]、[RegisterRegistrationRoute]、[RegisterAuthorizeRoute]、[RegisterTokenRoute]、[RegisterRevokeRoute]：注册全部 OAuth HTTP 路由；
//   - [NewClientResolver]：构造同时支持 DCR 与 CIMD 的客户端解析器。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、主要入口与阅读顺序
//   - oauth.go：包级入口说明
//   - origin.go：[RequestOrigin] 与 [WWWAuthenticate] 来源推导与质询头格式化
//   - metadata.go：RFC 9728 与 RFC 8414 无鉴权元数据端点
//   - dcr.go：RFC 7591 动态客户端注册端点（/oauth/register）
//   - cimd.go：CIMD 客户端元数据文档安全抓取、校验与缓存
//   - authorize.go：授权页面渲染、CSRF 保护与一次性授权码核验
//   - token.go：/oauth/token 兑换/刷新与 /oauth/revoke 令牌吊销端点
package oauth
