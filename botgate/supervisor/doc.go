// Package supervisor 托管进程内后台任务协程（HTTP 服务、插件后台循环等），
// 提供统一的取消传播与优雅退出能力。
//
// 本包属于中层领域包，当前仅依赖 Go 标准库，不依赖其他领域包、根包、调度器或任何插件包。
//
// 对外入口为 [Supervisor]、[New] 与 [TaskFunc]。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界与阅读顺序
//   - supervisor.go：[TaskFunc]、[Supervisor]、[New]、[Supervisor.Add]、[Supervisor.StartAsync]、[Supervisor.Wait] 与 [Supervisor.Run]
package supervisor
