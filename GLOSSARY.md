# HBots / BotGate 名词表（Glossary）

本文档定义了 HBots 与 BotGate 的统一核心概念与分层术语，确保架构文档、代码命名与日常沟通保持一致。

## 概念分层

```text
HBots（装配宿主：hbots/cmd/hbots + hbots/internal/server/{app,gateway,mcp}）
  │  装配 6 个平级子系统（auth/secret/httpclient/notify/ticket/cron）并暴露 REST/MCP/CLI/TUI
  ▼
Gate / Instance（*botgate.Instance，消费端定义 Gate 接口：Command / Query）
  │
  ▼
Engine（核心引擎：botgate/internal/core）
  ├── Pipeline / Starlark（botgate/internal/pipeline：脚本解析、guard -> run 门禁与同步执行）
  ├── Workflow（botgate/internal/workflow：异步持久化执行、sleep、wait_event、重启恢复）
  ├── Store（botgate/internal/store：SQLite runs 表与文件系统 *.star 仓库）
  ├── Supervisor（botgate/internal/supervisor：进程内后台任务托管与优雅退出）
  └── Plugin（contract.Plugin，经 botgate.WithPlugin 挂载的 Step / Provider / Background）
```

---

## 核心名词

| 层级 | 中文名 | 英文 / 代码标识 | 职责与定义 |
| :--- | :--- | :--- | :--- |
| **装配宿主** | **应用装配层** | `App` (`hbots/internal/server/app`) | HBots 唯一总装配层：读取配置与密钥、实例化 6 个平级业务子系统并通过 `botgate.WithPlugin` 挂载到 `*botgate.Instance`。 |
| **入口协议** | **服务传输层** | `Gateway` / `MCP` (`hbots/internal/server/gateway`, `hbots/internal/server/mcp`) | 将 `Gate` 暴露给外部协议的服务端入口：REST（`/v1/command`、`/v1/query`、`/healthz`）与 MCP（`/mcp`）；对应的客户端封装位于 `hbots/internal/client/*`。 |
| **系统边界** | **门面** | `Gate` / `*botgate.Instance` (`botgate`) | 调用方按需在消费端定义的入站接口，`*botgate.Instance` 隐式满足，仅暴露 `Command`（可写，同步或异步）与 `Query`（只读同步）两个执行原语。 |
| **控制中枢** | **引擎** | `Engine` (`botgate/internal/core`) | 门面之下的多流水线控制中枢，负责流水线查找校验、调用配额（`CallBudget`）、同步执行、异步前置 `guard*` 预检与异步任务分发；不反向依赖其他 `botgate/internal/*` 子包。 |
| **持久化底座** | **工作流执行器** | `Workflow` (`botgate/internal/workflow`) | `Engine` 下属的异步持久化执行底座（基于 `go-workflows` + `workflows.db`）：负责异步 `Run` 的持久化、确定性 Activity 记账、`sleep`/`wait_event` 挂起唤醒与进程重启恢复。 |
| **存储层** | **存储仓库** | `SQLiteStore` / `FSPipelineStore` (`botgate/internal/store`) | `SQLiteStore` 维护 `botgate.db` 中唯一的核心表 `runs`；`FSPipelineStore` 在启动时从磁盘加载 `*.star` 流水线到内存。 |
| **业务定义** | **流水线** | `Pipeline` (`*.star`) | 单条流水线的静态元数据声明（`kind` × `mode`）与 Starlark 编排脚本。系统对外暴露的业务/管理入口统一由 `*.star` 组装，不通过插件隐式注册。 |
| **阶段** | **阶段** | `Stage` (`guard*` / `run*` / `helper_*`) | 流水线中的顶层函数，严格按 `guard* -> run*` 成对交替：`guard*` 为只读、Fail-Closed 门禁；`run*` 为实际执行阶段；辅助函数统一以 `helper_*` 置于末尾。 |
| **执行记录** | **运行实例** | `Run` | 一次**异步** `Pipeline` 的持久化执行记录（存放在 `botgate.db` 的 `runs` 表，包含 `RunID`、状态、输入、错误）。同步流水线不落 `Run`。 |
| **契约层** | **插件契约** | `Contract` (`github.com/SongZihuan/hbots/contract`) | 独立的零业务依赖契约模块，统一定义 `Plugin`、`Registrar`、`Host`、`StepExecutor`、`ValueProvider`、`ValueResolver`、`SecretRef`、`SecretTemplate` 等接口与数据结构。 |
| **原子能力** | **步骤** | `Step` (`contract.StepExecutor` / `contract.StepCapabilities`) | 供流水线通过 `env.<ns>.<action>` 调用的最小能力单元，通过 `StepCapabilities` 声明只读（`ReadOnly`）与执行模式（`StepSync` / `StepAsync` / `StepBoth`）约束。 |
| **扩展单元** | **插件** | `Plugin` (`contract.Plugin`) | 独立可插拔的业务能力模块，通过 `botgate.WithPlugin` 挂载到内核；实现 `Register(r contract.Registrar)` 注册 `Step`、变量/密文 `Provider` 或后台任务。 |
| **业务模块** | **平级业务子系统** | `auth` / `secret` / `httpclient` / `notify` / `ticket` / `cron` | 6 个互相独立的 Go 模块，只接受纯 Go `Config`，各自通过 `NewService` 与 `NewPlugin` 对接 `hbots` 装配层，彼此禁止互引且不反向依赖 `botgate` / `hbots`。 |
| **注册与宿主** | **注册器 / 宿主** | `contract.Registrar` / `contract.Host` | `Registrar` 在启动期交给 `Plugin.Register(r)` 用于挂载能力；`Host` 在运行期向插件后台循环暴露宿主句柄。 |
| **后台托管** | **托管器** | `Supervisor` (`botgate/internal/supervisor`, `contract.BackgroundHost`) | 管理内核与插件注册的进程内后台协程（如轮询、监听、优雅关闭）生命周期的组件。 |
| **沙箱接口** | **上下文 / 环境** | `ctx` / `env` (`botgate/internal/pipeline`) | Starlark 脚本内的两个隔离对象：`ctx` 提供内核原语（`log`/`assert`/`var`/`secret`/`secret_format`/`set_var`/`query`/`command`/`sleep`/`wait_event`）；`env` 提供已挂载插件的 `Step` 以及内置 `sys.list_pipelines` / `sys.emit_event`。 |
| **配置与凭证** | **变量 / 密文提供者** | `contract.ValueProvider` / `contract.ValueResolver` | 按命名空间解析配置（`vars`）与密文（`secrets`）的后端。`runner` 为单次运行隔离的保留命名空间。 |
| **安全机制** | **不透明密文句柄** | `contract.SecretRef` / `contract.SecretTemplate` | `ctx.secret(...)` / `ctx.secret_format(...)` 返回的不可打印引用对象，防止脚本将明文打日志或返回给调用方；仅由消费方 `StepExecutor` 在执行时经 `contract.ResolveSecrets` 解包。 |
| **信号机制** | **事件** | `Event` (`sys.emit_event` / `ctx.wait_event`) | 外部 Webhook 或插件通过 `sys.emit_event` 发出的信号（`name` + `match_key` + `payload`），用于唤醒在 `ctx.wait_event` 挂起的异步 `Run`。 |
| **防爆炸保护** | **调用配额** | `botgate.CallLimits` / `core.CallBudget` | 限制子流水线嵌套深度（`max_depth`）与总调用次数（`max_calls`），跨同步/异步调用单调收紧。 |
