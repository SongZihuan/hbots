# BotGate 架构设计文档

BotGate 是面向 AI Agent 与人类协同的**纯 Go 嵌入式确定性编排微内核库**，整个模块对外**只暴露根包 `github.com/SongZihuan/hbots/botgate`**。它不提供 HTTP 服务、不读取配置文件或环境变量、不包含任何具体业务插件或用户/鉴权概念。所有对外协议（REST `/v1/command`、`/v1/query`、`/healthz`、`/mcp`）与业务子系统（`auth`、`secret`、`httpclient`、`notify`、`ticket`、`cron`）均由宿主（`hbots`）装配挂载。

## 1. 核心设计原则

1. **零密钥安全边界**：脚本层通过 `ctx.secret(...)` / `ctx.secret_format(...)` 仅能获取不透明的 `contract.SecretRef` 句柄；真实明文仅在实现了 `contract.StepExecutor` 的外部插件执行前按需解包。
2. **Core 零用户 / 零鉴权 / 零具体插件**：Core 仅维护 **1 张核心表（`runs`）**、2 个入方向方法（`Instance.Command` / `Instance.Query`）、2 个内部编排 Steps（`sys.list_pipelines` / `sys.emit_event`）和 2 个持久化挂起原语（`ctx.sleep`、`ctx.wait_event`）。
3. **Starlark 确定性编排 + `ctx`/`env` 物理隔离**：基于 `go.starlark.net`，脚本签名 `def run(ctx, inputs, env):`，严格遵循 `guard* -> run* -> ... -> helper_*` 顺序，`guard*` 只读且 Fail-Closed。
4. **显式二维声明（`kind` × `mode`）**：`query` 必须是同步只读；`command` 必须显式声明 `sync` 或 `async`。异步命令通过 `go-workflows` + `workflows.db` 持久化托管并支持跨进程重启无损恢复。
5. **统一插件契约 + 消费端接口**：插件反向接入接口由独立的 `github.com/SongZihuan/hbots/contract` 定义，`botgate.WithPlugin(p contract.Plugin)` 强类型挂载；调用方所需的 `Gate` 接口遵循 Go 习惯由消费端（如 `hbots/internal/server/gateway`、`mcp`）自行定义，`*botgate.Instance` 隐式满足。
6. **最小公开 API**：根包只暴露 `Config`、`CallLimits`、`Option`、`WithPlugin`、`New`、`Instance`（`Command`/`Query`/`AddBackground`/`Run`/`Close`）、`ExecuteRequest`、`ExecuteResult`、`RunStatus` 与标准哨兵错误。

## 2. 目录结构

```text
botgate/
├── botgate.go          # Instance, New, Command, Query, AddBackground, Run, Close
├── config.go           # Config 与 Validate
├── options.go          # WithPlugin(contract.Plugin)
├── types.go            # 对外再导出 ExecuteRequest/ExecuteResult/RunStatus/CallLimits 与哨兵错误
├── internal/
│   ├── core/           # 领域模型、错误码、端口、Engine、CallBudget、ProviderRegistry、StepScope（零其他 internal 依赖）
│   ├── pipeline/       # 纯内存 Starlark 解析与同步执行 + sys.* 内置 Steps
│   ├── store/          # SQLiteStore（botgate.db: 仅 runs 表）与 FSPipelineStore
│   ├── workflow/       # go-workflows + workflows.db（event_watches、sleep / wait_event）
│   └── supervisor/     # 进程内后台任务托管与优雅退出
└── tests/              # 基于轻量 mock contract.Plugin 的纯内核端到端测试
```

## 3. 依赖边界（由 `botgate/.golangci.yml` 与 `imports_test.go` 守卫）

- `botgate/internal/core/` 禁止反向依赖其他 `internal/*` 子包（单向 DAG）。
- `botgate` 根包与所有子包禁止依赖平级子系统（`auth`/`secret`/`httpclient`/`notify`/`ticket`/`cron`）、`hbots` 以及配置/CLI 框架（`koanf`/`viper`/`cobra`/`pflag` 等）。
- 外部调用方仅需依赖 `github.com/SongZihuan/hbots/botgate` 和 `github.com/SongZihuan/hbots/contract`。
