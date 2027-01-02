// Package daemon 实现独立后台通知守护进程：周期性经 client/approval 拉取未读通知，
// 调用原生桌面通知并按「先弹出、再原子落盘游标（0600）」策略去重，同时经 common/localipc
// 提供本机控制套接字（/status、/stop、/test）。
//
// 依赖边界：
//   - 可依赖 Go 标准库、beeep、gofrs/flock、internal/client/approval 与 internal/common/localipc；
//   - 禁止依赖 internal/client/gateway、botgate、internal/server 或 internal/ops。
//
// 主要入口：
//   - [RunService]：启动带单实例控制套接字的常驻通知守护进程；
//   - [Spawn]、[Stop]、[Probe]、[SendTest]：控制本机后台守护进程；
//   - [InstallAutostart]、[RenderAutostart]：生成/注册用户级开机自启配置；
//   - [Run]：无套接字的轻量轮询运行入口。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、主要入口与阅读顺序
//   - daemon.go：轻量轮询循环、通知格式化与基于 MessageID 的去重状态存储
//   - service.go：常驻守护进程服务、游标作用域、控制套接字与后台拉起逻辑
//   - install.go：macOS launchd / Linux systemd --user / Windows 计划任务生成与安装
//   - lock.go：守护进程单实例文件锁封装
//   - lock_unix.go：Unix 平台非阻塞 flock 文件锁实现
//   - lock_windows.go：Windows 平台 LockFileEx 文件锁实现
//   - detach.go：非 Windows 平台子进程会话分离与文件权限辅助
//   - detach_windows.go：Windows 平台子进程隐藏窗口与进程组创建参数
package daemon
