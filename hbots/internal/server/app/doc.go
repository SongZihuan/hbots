// Package app 是 HBots 服务端的唯一装配与宿主运行层：负责打开并挂载 7 个业务子系统与
// botgate 内核、组合 gateway 与 opsapi HTTP 处理器、通过 suture/v4 统一托管 HTTP 接入层与内核，
// 并将本机 IPC 控制面置于托管树之外以保证在全部资源释放后最后退出，同时提供目录初始化、离线校验与操作系统用户级服务管理。
//
// 依赖边界：
//   - 可依赖 botgate、7 个子系统、templates、suture/v4、kardianos/service 以及
//     internal/common/localipc、internal/common/opsapi、internal/server/config、
//     internal/server/gateway、internal/server/opsapi；
//   - 禁止依赖 cmd/、internal/ops 或 internal/client。
//
// 主要入口：
//   - [New]：根据 [config.Config] 打开 7 个子系统并装配 [*App] 与 [botgate.Instance]；
//   - [App.Serve]、[App.ServeWithOptions]：使用 suture/v4 托管内核、HTTP 端口与本机 IPC；
//   - [Run]、[RunForeground]：读取配置、加载并运行完整服务端实例；
//   - [Init]、[InitWithOptions]、[Pair]、[Probe]、[Halt]、[ShutdownBudget]、[ShutdownBudgetForHome]、[ControlService]：宿主生命周期操作；
//   - [Check]、[ListPipelines]：离线校验与流水线声明检查。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、主要入口与阅读顺序；
//   - app.go：[App] 结构体、[New] 子系统装配、运行态访问器与资源释放；
//   - suture.go：两层 suture/v4 托管树、端口监听服务与「接入层 → hook → 内核 → 存储 → 本机 IPC」关闭顺序；
//   - host.go：目录初始化、本机 control.sock 探测/配对/停止与 [Run] 入口；
//   - service.go：基于 kardianos/service 的用户级系统服务封装；
//   - service_exit_unix.go / service_exit_windows.go：平台退出钩子；
//   - inspect.go：离线配置与流水线校验辅助。
package app
