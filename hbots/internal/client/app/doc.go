// Package app 组装 HBots 普通用户客户端：负责读取 ~/.hbots/client.yaml、解析连接参数与
// 服务端地址、执行登录/登出/健康检查/流水线调用、启停与安装后台通知守护进程以及启动审批工作台 TUI。
//
// 依赖边界：
//   - 可依赖 Go 标准库、internal/client/config、internal/client/gateway、
//     internal/client/approval、internal/client/daemon、internal/client/tui 与 internal/common/localipc；
//   - 禁止依赖 botgate、业务子系统、internal/server、internal/ops 或 cmd/。
//
// 主要入口：
//   - [ResolveRuntime]、[ValidateServerURL]：运行时连接参数解析与 URL 校验；
//   - [ResolveConfigPath]、[CheckConfig]、[ResolveConfiguredURL]：供诊断命令读取与校验客户端配置；
//   - [Login]、[Logout]、[Health]、[Exec]：普通用户基础执行面操作；
//   - [DaemonStart]、[DaemonStop]、[DaemonStatus]、[DaemonTest]、[DaemonInstall]、[ProbeDaemon]、[RestartDaemon]：通知守护进程控制与探测；
//   - [LaunchWorkbench]、[TryRunBareTUI]：审批工作台 TUI 与裸命令快捷入口。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、主要入口与阅读顺序；
//   - app.go：退出码常量、[Error]、运行时解析、登录/登出/健康检查/流水线执行与错误分类；
//   - daemon.go：通知守护进程路径解析、启动/停止/状态/测试/自启安装与错误分类；
//   - tui.go：审批工作台 TUI 装配与裸 `hbots` 入口；
//   - app_test.go：外部测试，覆盖 URL 校验、JSON 输入解析、配置覆写路径与错误分类。
package app
