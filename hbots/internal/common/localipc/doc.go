// Package localipc 提供基于 Unix 域套接字的本机控制面 HTTP 服务端与客户端，
// 并配合单实例文件锁防止同一路径被多个进程重复占用。
//
// 依赖边界：
//   - 仅依赖 Go 标准库与 github.com/gofrs/flock；
//   - 不依赖 botgate、业务子系统、internal/server、internal/ops 或 internal/client。
//
// 主要入口：
//   - [Listen]：获取文件锁、清理陈旧套接字并启动 Unix 域套接字监听，返回 [*Server]；
//   - [Server.Serve]：托管本机控制 HTTP 请求直至上下文结束、收到停止信号或调用 POST /stop；
//   - [NewClient]：创建通过 Unix 域套接字访问控制面的 [*Client]。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、主要入口与阅读顺序；
//   - localipc.go：单实例控制面服务端 [Server]、客户端 [Client] 与状态响应定义；
//   - localipc_test.go：外部测试，覆盖单实例锁、陈旧套接字清理、权限与取消语义。
package localipc
