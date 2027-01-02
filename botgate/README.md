# BotGate

**面向 Cloud Bot / AI Agent 的零密钥带外网关与确定性流水线微内核库。**

BotGate 是一个纯 Go 嵌入式编排内核库，对外只暴露单一根包 `github.com/SongZihuan/hbots/botgate`。它不提供独立 CLI、不内置 HTTP 服务、不读取配置文件或环境变量，也不包含具体业务插件。

- **统一插件契约**：通过 `github.com/SongZihuan/hbots/contract` 的 `contract.Plugin` 接入外部能力（`botgate.WithPlugin`）。
- **极简入方向原语**：`*botgate.Instance` 直接暴露 `Command` 与 `Query` 两个方法，调用方按需在消费端定义接口。
- **Starlark 确定性编排**：基于 `go.starlark.net`，`ctx`（Core 原语）与 `env`（挂载插件）物理隔离，严格 `guard* -> run*` Fail-Closed 门禁。`ctx.command` / `ctx.query` 默认不向子流水线透传 secret；仅在显式传入 `secrets` 名称列表时原样转发对应 runner secret。
- **持久化异步运行时**：异步命令基于 `go-workflows` + SQLite（`workflows.db`），支持 `ctx.sleep` 与 `ctx.wait_event` 跨重启无损恢复。
- **协议与宿主分离**：REST API（`/v1/command`、`/v1/query`、`/healthz`）、MCP（`/mcp`）、CLI、TUI 与 6 个平级业务子系统（`auth`/`secret`/`httpclient`/`notify`/`ticket`/`cron`）均由 [`hbots`](../hbots/README.md) 装配托管。

## 最小嵌入示例

```go
inst, err := botgate.New(botgate.Config{
    DBPath:          "./data/botgate.db",
    WorkflowsDBPath: "./data/workflows.db",
    PipelinesDir:    "./pipelines",
}, botgate.WithPlugin(myContractPlugin))
if err != nil {
    return err
}

serveErr := make(chan error, 1)
go func() {
    serveErr <- inst.Serve(ctx)
}()
<-inst.Ready()

res, err := inst.Query(ctx, botgate.ExecuteRequest{
    PipelineName: "my.query",
    Inputs:       map[string]any{},
    Secrets:      map[string]string{"token": "..."},
})
```

`New` 只做纯构造与校验，不打开数据库也不启动 goroutine；阻塞式的 `Serve(ctx)` 负责打开资源、启动后台任务并在退出前完成清理。在 `Serve` 就绪前或返回后调用执行与流水线查询方法会返回 `botgate.ErrInvalidState`。

更多架构说明与核心术语见 [ARCHITECTURE.md](../ARCHITECTURE.md) 与 [GLOSSARY.md](../GLOSSARY.md)。
