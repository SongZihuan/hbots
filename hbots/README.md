# HBots

**面向人类的协作入口（CLI + TUI）。**

HBots 承接人类侧交互：本地初始化、通知收件与审批入口。它通过 BotGate 的标准 HTTP API 与网关通信，不接管 Bot 的大脑与推理运行时。

当前已迁入原 `botgate demo` 与交互式 TUI，提供 `hbots demo`。运维与 Agent 专用能力仍由 [BotGate](../botgate/README.md) 提供。

## 当前命令

```bash
go run ./cmd/hbots --help
go run ./cmd/hbots version
go run ./cmd/hbots demo --help
```

在交互终端直接运行 `hbots demo` 会启动原有 Bubble Tea TUI；非 TTY 下打印 `demo` 帮助。无头用法与迁入前一致：

```bash
go run ./cmd/hbots demo server init
go run ./cmd/hbots demo server run
go run ./cmd/hbots demo client me --as bot
```

## 开发

在仓库根目录使用 Go workspace（`go.work` 已包含 `./hbots`）：

```bash
cd hbots
go test ./...
go build ./...
golangci-lint run
```
