# BotGate 名词表（Glossary）

本文档定义了 BotGate 的统一核心概念与分层术语，确保架构文档、代码命名与日常沟通保持一致。

## 概念分层

```text
Gate（系统对外门面：Command / Query）
  │
  ▼
Engine（核心引擎：多流水线路由、配额、同步/异步分发、子流水线控制）
  ├── Pipeline / Starlark（单条流水线的脚本解析、guard -> run 门禁与沙箱执行）
  ├── Workflow（异步持久化执行器：Run 排队、sleep、wait_event 唤醒、重启恢复）
  └── Plugin（插件：统一提供 Step、Provider、Background）
```

---

## 核心名词

| 层级 | 中文名 | 英文 / 代码标识 | 职责与定义 |
| :--- | :--- | :--- | :--- |
| **系统边界** | **门面** | `Gate` (`pkg/gate`) | 整个系统的唯一入站契约，仅暴露 `Command`（可写，同步或异步）与 `Query`（只读同步）两个原语。 |
| **控制中枢** | **引擎** | `Engine` (`internal/engine`, `internal/internal/core`) | `Gate` 之下的多流水线控制中枢：`internal/engine` 提供最小引擎装配入口，`internal/internal/core` 实现流水线查找校验、调用配额（`CallBudget`）、同步执行、异步前置 `guard*` 预检及异步任务分发。 |
| **持久化底座** | **工作流执行器** | `Workflow` (`internal/internal/workflow`) | `Engine` 下属的可替换异步执行底座（默认基于 `go-workflows` + `workflows.db`）：负责异步 `Run` 的持久化、确定性 Activity 记账、`sleep`/`wait_event` 挂起唤醒与进程重启恢复。 |
| **业务定义** | **流水线** | `Pipeline` (`*.star`) | 单条流水线的静态元数据声明与 Starlark 编排脚本。系统对外暴露的业务/管理入口统一由 `PipelineStore` 中的 `*.star` 组装，不通过插件隐式注册。 |
| **阶段** | **阶段** | `Stage` (`guard*` / `run*`) | 流水线中的顶层函数，严格按 `guard -> run` 成对交替：`guard*` 为只读、Fail-Closed 门禁；`run*` 为实际执行阶段；辅助函数统一以 `helper_*` 置于末尾。 |
| **执行记录** | **运行实例** | `Run` | 一次**异步** `Pipeline` 的持久化执行记录（存放在 `botgate.db` 的 `runs` 表，包含 `RunID`、状态、输入、错误）。同步流水线不落 `Run`。 |
| **原子能力** | **步骤** | `Step` (`StepExecutor`) | 供流水线通过 `env.<ns>.<action>` 调用的最小能力单元（如 `auth.verify`、`http.get`、`work.create`），通过 `StepCapabilities` 声明只读与同步/异步能力。 |
| **扩展单元** | **插件** | `Plugin` (`plugins/*`, `internal/pluginhost`) | 独立可插拔的业务能力模块，自管私有数据与后台循环；通过 `Registrar` 注册 `Step`、变量/密文 `Provider` 或后台任务，仅依赖 `pkg/gate` 与 `pkg/plugin`。 |
| **入口协议** | **服务传输层** | `Server` (`internal/server/*`, 如 `internal/server/httpapi`) | 将 `Gate` 暴露给外部传输协议的服务端入口（如 HTTP/SSE/Webhook、未来 MCP），由 `internal/app` 装配；对应的客户端 SDK 位于 `pkg/client/*`（如 `pkg/client/httpapi`）。 |
| **注册与宿主** | **注册器 / 宿主** | `Registrar` / `Host` (`pkg/plugin`, `internal/pluginhost`) | `Registrar` 在启动期交给 `Plugin.Register(r)` 用于挂载能力；`Host` 在运行期向插件后台循环暴露 `Gate()`。 |
| **后台托管** | **托管器** | `Supervisor` (`internal/supervisor`) | 单二进制模式下管理所有插件后台协程（如 Cron 轮询、HTTP Server、插件 DB 优雅关闭）的生命周期组件。 |
| **沙箱接口** | **上下文 / 环境** | `ctx` / `env` | Starlark 脚本内的两个核心对象：`ctx` 提供系统原语（`log`/`assert`/`var`/`secret`/`set_var`/`query`/`command`/`sleep`/`wait_event`）；`env` 提供已挂载插件的 `Step`。 |
| **配置与凭证** | **变量 / 密文提供者** | `ValueProvider` / `ValueResolver` | 按命名空间解析配置（`vars`）与密文（`secrets`）的后端（如 `env`、`op`、`vault`）。`runner` 为单次运行隔离的保留命名空间。 |
| **安全机制** | **不透明密文句柄** | `SecretRef` / `SecretTemplate` | `ctx.secret(...)` 返回的不可打印引用对象，防止脚本将明文打日志或返回给调用方；仅由消费方 `Step` 在执行时解包。 |
| **信号机制** | **事件** | `Event` | 外部 Webhook 或插件通过 `sys.event.emit` 发出的信号（`name` + `match_key` + `payload`），用于唤醒在 `ctx.wait_event` 挂起的异步 `Run`。 |
| **防爆炸保护** | **调用配额** | `CallLimits` / `CallBudget` | 限制子流水线嵌套深度（`max_depth`）与总调用次数（`max_calls`），跨同步/异步调用单调收紧。 |
