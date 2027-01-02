// Package approval 封装用户侧的审批业务能力（工单查询与批准/驳回、通知收件箱拉取、
// GitHub PR 审批流校验），建在底层 client/gateway 协议客户端之上，供 daemon 与 tui 复用。
//
// 依赖边界：
//   - 可依赖 Go 标准库、internal/client/config 与 internal/client/gateway；
//   - 禁止依赖 botgate、业务子系统、internal/server 或 internal/ops。
//
// 主要入口：
//   - [New]、[Open]：构造审批流客户端 [*Client]（支持 githubflow.* 与 notify.pull）；
//   - [HTTPInboxClient]：实现 [InboxClient]，按 seq 增量拉取未读通知条目；
//   - [HTTPWorkbenchClient]：实现 [WorkbenchAPI]，驱动 TUI 工作台查询工单、收件箱与提交审批。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、主要入口与阅读顺序；
//   - approval.go：[*Client]、[Ticket]、[Flow]、[Inbox] 及审批流查询/批准/驳回实现；
//   - inbox.go：[InboxItem]、[InboxAction]、[InboxClient] 与 [HTTPInboxClient] 实现；
//   - workbench.go：[ApprovalTicket]、[AsyncCommandError]、[WorkbenchAPI] 与 [HTTPWorkbenchClient]；
//   - approval_test.go：覆盖配置加载、抗伪造字段叠加与收件箱分页去重测试。
package approval
