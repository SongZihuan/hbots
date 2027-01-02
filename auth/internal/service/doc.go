// Package service 实现人类与 Bot 用户的身份认证、静态令牌、签名票据、渠道绑定
// 与 OAuth 2.1 授权存储服务，所有持久化数据均保存在 SQLite 中。
//
// 依赖边界：
//   - 仅依赖 Go 标准库与 modernc.org/sqlite；
//   - 禁止依赖 contract、internal/plugin、其他平级子系统、botgate 或 hbots。
//
// 主要入口：
//   - [New]、[Service.Close]：打开与关闭 SQLite 身份服务；
//   - [Config]：数据库路径与 HMAC 签名密钥配置。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、主要入口与阅读顺序
//   - service.go：[Service] 结构体定义与 [New]、[Service.Close] 生命周期
//   - config.go：[Config] 配置结构体、状态/角色常量与合法性校验
//   - types.go：[User]、[TokenInfo] 及持久化状态结构
//   - store.go：SQLite 连接打开、WAL/权限设置与各表 schema 初始化
//   - users.go：用户初始化、创建、改名、角色调整与冻结解冻
//   - tokens.go：静态令牌签发、常量时间校验、吊销与查询
//   - resign.go：[SignedContext] 请求指纹计算、HMAC 签发与绑定校验
//   - bindings.go：外部渠道用户绑定与受限流水线令牌签发
//   - oauth_types.go：OAuth 2.1 客户端、授权码、令牌与会话结构体及错误定义
//   - oauth_redirect.go：OAuth 重定向 URI、PKCE S256 与资源目标校验
//   - oauth.go：OAuth 动态客户端注册、一次性授权码、令牌签发/轮换/吊销与会话查询
package service
