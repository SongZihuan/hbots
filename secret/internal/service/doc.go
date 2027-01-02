// Package service 实现基于 SQLite 与 AES-256-GCM 的加密密钥库及不透明句柄提供者，
// 支持 X25519 + HKDF-SHA256 密封写入，且不自行读写或生成密钥旁路文件。
//
// 依赖边界：
//   - 仅依赖 Go 标准库与 modernc.org/sqlite；
//   - 禁止依赖 contract、internal/plugin、其他平级子系统、botgate 或 hbots。
//
// 主要入口：
//   - [New]、[Open]、[Service.Close]：打开与关闭加密密钥库；
//   - [Seal]：使用服务端 X25519 公钥密封明文密钥。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、主要入口与阅读顺序
//   - service.go：[Service] 结构体定义及 [New]、[Open]、[Service.Close] 生命周期
//   - config.go：[Config] 配置结构体、密钥长度常量与校验
//   - crypto.go：X25519 + HKDF-SHA256 + AES-256-GCM 密封与解封原语
//   - store.go：SQLite 连接打开、secrets 表初始化、加载写入与权限收紧
//   - vault.go：密钥读写删除查询、不透明 [Handle] 与 [Resolver] 实现
package service
