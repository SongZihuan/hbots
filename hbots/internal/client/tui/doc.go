// Package tui 提供基于 Bubble Tea 的人类审批工作台终端界面，建在 internal/client/approval
// 与 internal/client/daemon 之上，用于浏览待审工单、通知收件箱、提交批准/驳回并操控本机 daemon。
//
// 依赖边界：
//   - 可依赖 Go 标准库、bubbletea、internal/client/approval、internal/client/daemon 与 internal/common/localipc；
//   - 禁止依赖 internal/client/gateway、botgate、internal/server 或 internal/ops。
//
// 主要入口：
//   - [RunWorkbench]、[NewWorkbench]：启动或构建审批工作台 TUI；
//   - [LocalDaemonControl]：通过本机 daemon.sock 探测、启停与测试后台通知守护进程；
//   - [Run]：旧版单视图 PR 审批收件箱 TUI 入口。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、主要入口与阅读顺序；
//   - tui.go：对外类型别名与主要入口汇总说明；
//   - workbench.go：双标签审批工作台状态机、daemon 状态栏与快捷键处理；
//   - inbox.go：PR 审批流收件箱视图状态机与操作确认逻辑。
package tui
