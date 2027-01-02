// Package service 实现基于 SQLite 的通用审批工单状态机，维护工单快照与决策事件记录。
//
// 依赖边界：
//   - 仅依赖 Go 标准库与 modernc.org/sqlite；
//   - 禁止依赖 contract、internal/plugin、其他平级子系统、botgate 或 hbots。
//
// 主要入口：
//   - [Open]、[Service.Close]：打开与关闭 SQLite 审批工单服务；
//   - [Service.Create]、[Service.Get]、[Service.List]、[Service.Approve]、[Service.Reject]：工单生命周期操作。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、主要入口与阅读顺序
//   - service.go：[EventSink]、[Ticket]、[Service] 定义与 [Open]/[Service.Close] 生命周期
//   - config.go：[Config]、状态/事件常量与配置校验
//   - ticket.go：工单创建、查询、列表以及批准/驳回状态机与事件发射
//   - store.go：数据库文件权限控制、行扫描、快照深拷贝与随机 ID 辅助
package service
