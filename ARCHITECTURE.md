# HBots 架构设计文档

HBots 是一个由多个独立 Go 模块组成的 Go workspace（`go.work`）项目，围绕零密钥带外网关与确定性编排微内核 `botgate`，采用「契约独立、内核极简、业务子系统平级隔离、单一宿主装配」的分层架构。

## 1. 总体分层与模块拓扑

```text
hbots/ （唯一装配层与宿主二进制：CLI / TUI / REST / MCP）
  ├── 装配并挂载 7 个平级业务子系统（通过 NewService + NewPlugin）
  │     ├── auth/        身份、角色、验票换签与不可变请求指纹
  │     ├── secret/      加密密钥存储与不透明句柄提供器
  │     ├── httpclient/  HTTPS 出站传输与密钥句柄注入
  │     ├── notify/      按主体/角色路由的通知与内置 Inbox
  │     ├── ticket/      通用工单状态机与状态变更事件
  │     ├── cron/        进程内定时轮询调度
  │     └── hook/        入站 Webhook 回调（与 cron 对称：cron 按时间触发流水线，hook 按外部回调触发流水线）
  ├── 嵌入 botgate/（纯 Go 编排微内核库，仅暴露根包）
  └── 仅通过消费端 Gate 接口调用 *botgate.Instance 的 Command / Query
        │
        ▼
contract/ （零业务依赖的统一插件与步骤契约）
```

各层职责与边界如下：

- **契约层（`contract/`，`github.com/SongZihuan/hbots/contract`）**：定义 `Plugin`、`Registrar`、`Host`、`BackgroundHost`、`StepExecutor`、`StepCapabilities`、`ValueProvider`、`ValueResolver`、`SecretRef`、`SecretTemplate` 与 `ResolveSecrets` 等跨模块接口，不依赖 `botgate`、`hbots` 或任何业务子系统。
- **编排微内核（`botgate/`，`github.com/SongZihuan/hbots/botgate`）**：纯 Go 嵌入式确定性编排内核库，整个模块对外**只暴露根包**。不提供 HTTP 服务、不读取配置文件或环境变量，不包含具体业务插件或用户/鉴权概念。
- **平级业务子系统（`auth/`、`secret/`、`httpclient/`、`notify/`、`ticket/`、`cron/`、`hook/`）**：7 个互相独立的 Go 模块。它们只接受调用方填好的纯 Go `Config`（带 `Validate()`），不读配置文件或环境变量，不引入配置/CLI 框架，禁止互相 import，也禁止反向依赖 `botgate` 或 `hbots`。对外暴露 `NewService(...)` 与 `NewPlugin(...)`（实现 `contract.Plugin`）。`hook/` 与 `cron/` 对称：`cron` 在进程内按计划触发流水线，`hook` 在收到外部回调后校验请求头、落库去重并异步触发流水线；二者都不自行调用内核，由 `hbots` 注入 Runner。
- **唯一装配层与宿主二进制（`hbots/`）**：仓库对外唯一二进制。负责读取配置文件、环境变量与工作区模板，实例化 6 个子系统并通过 `botgate.WithPlugin` 挂载到 `botgate.New(...)`，同时通过 `hbots/internal/server/gateway` 与 `hbots/internal/server/mcp` 暴露 REST（`/v1/command`、`/v1/query`、`/healthz`）、`hook` 模块的入站回调（`/v1/hooks/{name}`）与 MCP（`/mcp`）协议，以及人类端 CLI / TUI。

## 2. 核心设计原则

1. **零密钥安全边界**：脚本层通过 `ctx.secret(...)` / `ctx.secret_format(...)` 仅能获取不透明的 `contract.SecretRef` / `contract.SecretTemplate` 句柄；真实明文仅在实现了 `contract.StepExecutor` 的外部插件执行前按需经 `contract.ResolveSecrets` 解包。
2. **Core 零用户 / 零鉴权 / 零具体插件**：`botgate` Core 仅维护 **1 张核心表（`runs`）**、2 个入方向方法（`Instance.Command` / `Instance.Query`）、2 个内部编排 Steps（`sys.list_pipelines` / `sys.emit_event`）和 2 个持久化挂起原语（`ctx.sleep`、`ctx.wait_event`）。
3. **Starlark 确定性编排 + `ctx`/`env` 物理隔离**：基于 `go.starlark.net`，脚本签名 `def run(ctx, inputs, env):`，严格遵循 `guard* -> run* -> ... -> helper_*` 顺序，`guard*` 只读且 Fail-Closed。
4. **显式二维声明（`kind` × `mode`）**：`query` 必须是同步只读；`command` 必须显式声明 `sync` 或 `async`。异步命令通过 `go-workflows` + `workflows.db` 持久化托管并支持跨进程重启无损恢复。
5. **统一插件契约 + 消费端接口**：插件反向接入接口由独立的 `github.com/SongZihuan/hbots/contract` 定义，`botgate.WithPlugin(p contract.Plugin)` 强类型挂载；调用方所需的 `Gate` 接口遵循 Go 习惯由消费端（如 `hbots/internal/server/gateway`、`hbots/internal/server/mcp`）自行定义，`*botgate.Instance` 隐式满足。
6. **最小公开 API**：`botgate` 根包只暴露 `Config`、`CallLimits`、`Option`、`WithPlugin`、`New`、`Instance`（`Command`/`Query`/`AddBackground`/`Run`/`Close`）、`ExecuteRequest`、`ExecuteResult`、`RunStatus` 与标准哨兵错误。
7. **单一装配层与子系统零配置耦合**：配置文件解析、环境变量覆盖、默认值合并与服务装配全部集中在 `hbots`；`botgate` 与 7 个平级业务子系统均只接收调用方填充的纯 Go `Config`。`hook` 的配置项由该模块自己的 `Config` 定义，`hbots` 只做透传与路径解析。

## 3. 目录结构

```text
.
├── go.work                 # Go workspace，纳管以下全部独立模块
├── contract/               # 统一契约模块（Plugin, StepExecutor, SecretRef, ValueResolver 等）
├── botgate/                # 编排微内核模块（唯一对外暴露根包）
│   ├── botgate.go          # Instance, New, Command, Query, AddBackground, Run, Close
│   ├── config.go           # Config 与 Validate
│   ├── options.go          # WithPlugin(contract.Plugin)
│   ├── types.go            # 对外再导出 ExecuteRequest/ExecuteResult/RunStatus/CallLimits 与哨兵错误
│   ├── internal/
│   │   ├── core/           # 领域模型、错误码、端口、Engine、CallBudget、ProviderRegistry、StepScope（零其他 internal 依赖）
│   │   ├── pipeline/       # 纯内存 Starlark 解析与同步执行 + sys.* 内置 Steps
│   │   ├── store/          # SQLiteStore（botgate.db: 仅 runs 表）与 FSPipelineStore
│   │   ├── workflow/       # go-workflows + workflows.db（event_watches、sleep / wait_event）
│   │   └── supervisor/     # 进程内后台任务托管与优雅退出
│   └── tests/              # 基于轻量 mock contract.Plugin 的纯内核端到端测试
├── auth/                   # 身份、角色、验票换签与不可变请求指纹
├── secret/                 # 加密密钥存储与不透明句柄提供器
├── httpclient/             # HTTPS 出站传输与密钥句柄注入
├── notify/                 # 按主体/角色路由的通知与内置 Inbox
├── ticket/                 # 通用工单状态机与状态变更事件
├── cron/                   # 进程内定时轮询调度
├── hook/                   # 入站 Webhook：与 cron 对称的回调触发子系统
└── hbots/                  # 唯一装配层与宿主二进制
    ├── cmd/hbots/          # CLI 入口（server/ops/client/version）
    └── internal/
        ├── server/
        │   ├── app/        # 装配平级子系统并挂载到 botgate.Instance
        │   ├── config/     # 服务端配置与环境变量加载
        │   ├── control/    # 离线控制面服务：用户/Token/密钥管理、工作区发现与服务状态检查
        │   ├── gateway/    # REST 网关（/v1/command, /v1/query, /healthz）并挂载 hook 的 /v1/hooks/*
        │   └── mcp/        # MCP 协议入口（/mcp）
        └── client/
            ├── config/     # 人类客户端配置（~/.hbots/config.yaml）
            ├── daemon/     # 客户端守护进程交互
            ├── gateway/    # 客户端网关调用封装
            ├── httpapi/    # HTTP API 客户端
            └── tui/        # 审批工作台 TUI
```

## 4. 依赖边界与静态守卫

- **`botgate` 内部单向 DAG**：`botgate/internal/core/` 禁止反向依赖其他 `botgate/internal/*` 子包，由 `botgate/.golangci.yml` 守卫。
- **内核与子系统零配置耦合**：`botgate` 根包与所有子包以及 7 个平级业务子系统均禁止依赖 `hbots` 以及配置/CLI 框架（`koanf`、`viper`、`cobra`、`pflag` 等）。
- **子系统横向隔离**：7 个平级子系统（`auth`、`secret`、`httpclient`、`notify`、`ticket`、`cron`、`hook`）之间禁止互相 import，也禁止反向依赖 `botgate`。上述边界由各模块 `.golangci.yml` 中的 `depguard` 与 `forbidigo` 在 `make lint` / `make check` 及 CI 中强制执行。
- **宿主分层边界**：`hbots/internal/client/` 禁止导入 `botgate` 与 `hbots/internal/server/`、`hbots/cmd/` 禁止直接导入内核/契约/业务子系统（强制经 `internal/` 调用），且非 `cmd/` 包禁止反向导入 `hbots/cmd/`；均由 `hbots/.golangci.yml`（`depguard`）统一守卫。
- **外部调用方最小依赖**：嵌入 BotGate 内核仅需依赖 `github.com/SongZihuan/hbots/botgate` 和 `github.com/SongZihuan/hbots/contract`。

核心术语定义见 [GLOSSARY.md](./GLOSSARY.md)。
