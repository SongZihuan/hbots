// Package workflow 实现基于 go-workflows 与独立 SQLite 数据库（workflows.db）的异步持久化执行引擎，
// 支持分段执行、定时器挂起、外部事件等待与重启断点续跑。
package workflow
