// Package callctx 提供挂在 context.Context 上的调用预算跟踪工具，
// 支持预算创建、收紧、派生、快照与从快照恢复，防止子流水线与步骤递归失控。
package callctx
