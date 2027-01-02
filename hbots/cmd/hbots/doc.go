// Package main 是 hbots 统一命令行入口，提供服务端运行与离线校验（server）、
// 远程管理运维（ops）、普通用户执行与审批工作台/守护进程（client）、环境自检（doctor）、
// 版本查询（version）与自更新（update）子命令。
//
// 依赖边界（见 .go-arch-lint.yml 与 .golangci.yml）：
//   - 仅作为薄 CLI 外壳，非测试代码仅允许依赖 internal/server/app、internal/client/app、internal/ops/app 与 internal/common/opsapi；
//   - 禁止直接导入 botgate、contract 或任何业务子系统，也禁止被其他包导入。
//
// 主要入口：
//   - [main]：执行 Cobra 根命令并根据退出码退出进程；
//   - [newRootCmd]：组装全部子命令。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、主要入口与阅读顺序
//   - main.go：程序入口、[newRootCmd] 与子命令错误退出码映射
//   - server.go：server 子命令（init/serve/check/status/pair/stop/service 等）
//   - ops.go：ops 子命令（auth/secret/pipeline/template/pair 等）
//   - ops_webhook.go：ops webhook 出站通知子命令
//   - client.go：client 子命令（login/logout/health/cmd/query 等）
//   - client_daemon.go：client daemon 通知守护进程管理子命令
//   - client_tui.go：client tui 审批工作台子命令
//   - doctor.go：doctor 环境与权限自检子命令
//   - version.go：version 构建版本与 Git 提交信息子命令
//   - update.go：update 在线检查、下载校验与原子替换自更新流程
//   - update_restart.go：自更新后在途服务/守护进程检测与重启辅助
//   - update_proc_darwin.go：macOS 平台读取进程命令行与环境变量实现
//   - update_proc_linux.go：Linux 平台从 /proc 读取进程命令行与环境变量实现
//   - update_proc_windows.go：Windows 平台读取进程命令行与环境变量实现
//   - update_proc_other.go：其他平台进程信息读取回退占位实现
package main
