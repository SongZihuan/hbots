// Package service 实现基于 SQLite 与 robfig/cron/v3 的进程内定时任务调度服务，
// 支持静态与动态任务持久化、防重入执行以及进程内触发令牌校验。
// 在 ctx 取消后，Run 会等待全部在途任务完成并返回 nil。
//
// 依赖边界：
//   - 仅依赖 Go 标准库、modernc.org/sqlite 与 github.com/robfig/cron/v3；
//   - 禁止依赖 contract、internal/plugin、其他平级子系统、botgate 或 hbots。
//
// 主要入口：
//   - [New]、[Service.Close]：创建与关闭定时调度服务；
//   - [Service.Run]、[Service.Register]、[Service.Unregister]、[Service.Status]：调度运行与动态任务管理。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、主要入口与阅读顺序
//   - service.go：[Service] 结构体定义及 [New]、[Service.Close] 生命周期
//   - config.go：[JobSpec]、[Runner]、[Config]、[JobStatus] 与配置校验
//   - schedule.go：cron 表达式、@every 周期与固定间隔调度解析
//   - scheduler.go：任务动态注册、调度引擎运行、防重入触发与错误摘要
//   - store.go：SQLite jobs 表初始化、静态/动态任务同步与状态持久化
package service
