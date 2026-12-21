# HBots

**面向人类的协作入口（CLI + TUI）。**

HBots 承接人类侧交互：本地初始化、通知收件与审批入口。它通过 BotGate 的标准 HTTP API 与网关通信，不接管 Bot 的大脑与推理运行时。

本模块目前只提供可运行的 CLI 骨架，后续会迁入现有 `demo` / TUI，并补充人类侧 `init` 等命令。运维与 Agent 专用能力仍由 [BotGate](../botgate/README.md) 提供。

## 当前命令

```bash
go run ./cmd/hbots --help
go run ./cmd/hbots version
```

## 开发

在仓库根目录使用 Go workspace（`go.work` 已包含 `./hbots`）：

```bash
cd hbots
go test ./...
go build ./...
golangci-lint run
```
