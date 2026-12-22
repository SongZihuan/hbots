# BotGate 架构设计文档

本文档记录 BotGate 的核心设计哲学、领域模型、微内核六边形架构、Starlark 确定性编排模型及 2B 演进扩展点。

---

## 1. 核心设计哲学

BotGate 是面向 AI Agent（Cloud Bot / Local Agent）与人类协同的**零密钥带外网关与确定性执行底座**，核心围绕六条设计原则展开：

1. **零密钥安全边界（Zero-Secret Action Bus）**
   假设 Agent 所在环境随时可能被 Prompt Injection 劫持，因此 Agent 物理上不持有任何第三方真实密钥，仅持有代表自身身份的 `AGENT_TOKEN`。脚本层通过 `ctx.secret(...)` / `ctx.secret_format(...)` 仅能获取不透明的 `SecretRef` 句柄（`str()`、日志、通知与返回值自动脱敏为 `<secret:...>`，写入 `workflows.db` 也只存引用标记）；真实明文仅在 Binding（如 `plugins/http`）执行外部 I/O 前临时解包。
2. **Core 零用户/零鉴权（身份与审批彻底插件化）**
   Core 本身不包含任何 `User`、`Agent`、`Role`、`Authenticator` 或 `Authorizer` 概念。HTTP/RPC/Webhook/Cron 入口壳只做协议解包：普通参数进 `inputs`，签名/Token 等调用证明进 `secrets.runner`。所有身份核验（本地 Bot 库、企业 SSO/OIDC、Webhook 验签）与细粒度授权全部收口到流水线的 `guard_*` 阶段和可插拔的 `plugins/auth`（或企业自有插件）中。
3. **极简微内核（Core 只保留不可再分的原语）**
   Core 仅维护 **1 张核心表（`runs`）**、2 个入方向原语（`Command` / `Query`）、2 个 Core 内部编排 Steps（`sys.list_pipelines` / `sys.emit_event`）和 2 个持久化挂起原语（`ctx.sleep`、`ctx.wait_event`）。身份认证（`plugins/auth`）、审批/待办（`plugins/work`）、通知收件箱（`plugins/channel`）、出站通知（`plugins/notify`）、GitHub 连接器（`plugins/githubflow`）、定时调度（`plugins/cron`）、KV 存储（`plugins/kv`）均以平等的 Binding 插件挂载。所有对外可调用流水线统一由 `*.star` 声明门禁。
4. **Starlark 确定性编排 + `ctx`/`env` 命名空间物理隔离**
   采用 `go.starlark.net`（类 Python 确定性沙箱，无 `while`、无系统时间/随机数/本地 IO）作为唯一编排引擎，与 `go-workflows` 的事件溯源重放天生契合。脚本签名为 `def run(ctx, inputs, env):`：
   * `ctx` 专属于 Core 运行时原语（永不与插件名冲突）；
   * `env` 专属于动态挂载的外部 Bindings（如 `env.http.*`、`env.kv.*`、`env.work.*`、`env.channel.*`）。
5. **显式二维声明与能力隔离（`kind` × `mode`）**
   * `kind` 声明**有无副作用**（`"query"` 只读 / `"command"` 有副作用），`mode` 声明**执行方式**（`"sync"` 返回即完成 / `"async"` 返回即受理）。
   * `kind="query"` 必须是同步的（默认 `mode="sync"`，显式写 `mode="async"` 在解析期直接报错），原地同步执行并返回 `200 OK` 与 `output`。
   * `kind="command"` 必须显式声明 `mode="sync"` 或 `mode="async"`：同步命令原地返回 `200 OK`，异步命令交由持久化 `Runtime`（`go-workflows`）托管并返回 `202 Accepted` 与 `run_id`，跨进程重启毫秒级无损恢复。
   * 运行时按 `(kind, mode)` 对 `ctx` 与 `env` 做能力裁剪：同步模式不提供 `ctx.sleep`/`ctx.wait_event`；各插件通过 `StepCapabilities` 声明读写属性与同步/异步支持范围，未授权的 Step 既不暴露在 `env` 中也无法被调用。
6. **六边形架构（Ports & Adapters）**
   所有存储（`PipelineStore`、`Store`）、外部设施连接器（`Plugin`）、后台托管（`supervisor`）与协议服务壳（`internal/server` / `internal/server/httpapi`）全部外置解耦，由 `internal/app` 纯装配为单二进制零依赖程序。

---

## 2. 系统架构与包边界

```text
  [HTTP API / CLI]     [plugins/cron]     [Webhook Ingress]     [MCP / 企业消息网关]
         \                   |                   /                     /
          +------------------+------------------+---------------------+
                             |  标准入方向：gate.Gate (Command / Query)
                             v
+---------------------------------------------------------------------------------+
|            internal/engine -> internal/internal/core (Pure Passive Engine)      |
|                                                                                 |
|  - 仅暴露 Command() 与 Query()，零用户/鉴权概念、零 Trigger、零定时循环         |
|  - 校验 PipelineKind/Mode 与 CallBudget 配额，异步受理前同步预检第 1 个 guard*   |
|  - Query / Sync Command: 原地执行 Starlark 或内置 Step 并立即返回 Output        |
|  - Async Command: 持久化 Run -> 移交 Workflow 执行器                            |
+---------------------------------------------------------------------------------+
       |                             |                             |
       v                             v                             v
[internal/internal/store]   [internal/internal/workflow]  [internal/internal/pipeline]
(botgate.db WAL:            (go-workflows +               (纯内存 Starlark 解析/执行,
 仅 runs 表;                 workflows.db +                严格 guard*->run* 顺序,
 FSPipelineStore)            event_watches;                2 个内部 sys.* Steps,
                             sleep / wait_event)           零磁盘/DB IO)
                                     |
                                     v  通过 env.<plugin>.<op> 调度
     +-------------------+-----------+-----------+-------------------+
     v                   v                       v                   v
[plugins/auth]     [plugins/http]          [plugins/kv]        [plugins/work]
(auth.db 联邦身份  (零密钥 HTTP 请求)       (kv.db 通用状态)     (works.db 审批工单 ->
 + auth.verify)                                                 env.sys.emit_event 唤醒)
                         |                                           |
                         v                                           v
                   [plugins/env]                               [plugins/channel]
                   (vars/secrets Provider)                     (inbox.db + SSE + Webhook)
```

### 目录与包职责映射（CF Workers Bindings 风格彻底隔离）

| 路径 | 角色 | 核心职责 | 内部依赖边界 |
| :--- | :--- | :--- | :--- |
| `botgate/` (`botgate`) | **嵌入式微内核公开门面** | 向调用方暴露纯 Go 装配入口：`Config`（纯 struct + `Validate`，不读文件/环境变量）、`New` / `Gate` / `AddBackground` / `Run` / `Close`，以及 `WithPlugin`。变量与密文 Provider 由插件通过 `Registrar` 注册。导出签名不出现 `internal/` 类型。 | 可依赖 `internal/app` 装配，**禁止**依赖 `internal/config` 或配置加载库 |
| `pkg/gate/` (`gate`) | **调用方与宿主契约** | 定义引擎对外核心模型与入口契约（零用户/鉴权/具体业务插件概念）：`Gate`、`PipelineStore`、`CallLimits`、`Pipeline`、`StepSpec`、`Run`、`ExecuteRequest`、`ExecuteResult` 与标准哨兵错误。 | **零内部依赖**（仅标准库，`depguard` 禁止反向依赖 `pkg/plugin`） |
| `pkg/plugin/` (`plugin`) | **插件开发 SDK** | 定义插件与扩展能力契约：`Plugin`、`Registrar`、`Host`、`StepExecutor`、`StepState`、二维 `StepCapabilities`、`ValueProvider`/`ValueResolver`、不透明密文句柄 `SecretRef`/`SecretTemplate`/`ResolveSecrets`，以及供下游子系统隐式满足的纯标准库消费端接口（`SecretLookup`、`BackgroundLoop`、`EventSink`/`EventHandler`、`NotifySink`）。 | **仅依赖 `pkg/gate`** |
| `pkg/client/httpapi/` (`httpapi`) | **HTTP 客户端 SDK** | 面向核心协议 `/v1/command`、`/v1/query`、`/healthz` 的标准 HTTP 客户端，供下游项目、Webhook 网关与 CLI 复用。 | **仅依赖标准库** |
| `pkg/services/{auth,channel,notify,githubflow,webhook}/` | **独立外围基础设施服务** | 可独立复用或挂载的参考基础设施（`auth` 身份库、`channel` 消息落库+SSE 广播+HTTP/SSE 客户端、`notify` 出站投递/签名/重试/回调验签、`githubflow` GitHub PR/CI/合并/发版与审批锁存储、`webhook` 外部回调转发网关），零 `pkg/plugin` 依赖；供 `plugins/*` 薄封装接入，也供 `hbots` demo 或外部宿主直接管理。 | **仅依赖标准库与 `pkg/gate`/`pkg/client/httpapi`** |
| `host/` | **跨模块嵌入契约** | 向其他 Go 模块公开 `internal/app` 的最小装配入口（`LoadConfig` / `Init` / `Build`），避免外部模块导入 `botgate/internal`。不改变微内核零用户、零鉴权边界。 | `internal/app` |
| `internal/server/` (`server`) | **协议服务收口层** | 统一聚合所有对外协议服务配置（`server.Config`）与生命周期（`server.Server`），向下编排 `httpapi`（及未来 `mcp`），向上屏蔽协议细节。 | **仅依赖 `pkg/gate` 与 `internal/server/*`** |
| `internal/server/httpapi/` (`httpapi`) | **HTTP 协议服务端** | 将 `gate.Gate` 暴露为极简核心 HTTP 服务（仅 `/v1/command`、`/v1/query`、`/healthz`）；零业务插件概念、不做业务鉴权，仅把 Header Token/签名注入 `ExecuteRequest.Secrets`（`secrets.runner`）。 | **仅依赖 `pkg/gate`**（未来与 `internal/server/mcp` 平级解耦） |
| `internal/app/` | **应用装配宿主** | 组装 `Engine`、`Supervisor`、`pluginhost`、`server` 与四层配置加载，零具体插件子包与协议子包依赖。 | `internal/engine`、`internal/server`、`internal/pluginhost`、`internal/supervisor`、`internal/config` |
| `internal/engine/` | **引擎装配入口** | `Init`/`New` 组装最小可用引擎，**零插件包依赖**。 | `internal/internal/*`、`pkg/gate`、`pkg/plugin` |
| `internal/internal/core/` | **纯核心引擎** | `Engine` 实现 `gate.Gate`（仅 `Command`/`Query`、零用户概念、异步前置 `guard` 预检）；内部持有 `CallBudget`/`DeriveCall`、`Event` 路由定义与 `ProviderRegistry`（管理命名空间 `vars`/`secrets`）。 | 仅依赖 `pkg/gate`、`pkg/plugin`（编译器强隔离） |
| `internal/internal/store/` | Core 存储适配器 | `SQLiteStore`（WAL 模式 `botgate.db`，**仅 1 张表：`runs`**）与 `FSPipelineStore`（实现 `gate.PipelineStore`，封装全部 `*.star` 磁盘读写）。 | 仅依赖 `pkg/gate`（编译器强隔离） |
| `internal/internal/workflow/` | 异步持久化工作流执行器 | `Runner` 封装 `go-workflows` + `workflows.db`（自管 `event_watches` 索引），提供 `sleep` 与 `wait_event` 两个原子挂起原语，以及确定性子流水线调用 Activities 与跨重启配额、`vars.runner`/`secrets.runner` 透传。 | `pkg/gate`, `pkg/plugin`, `core`, `pipeline` |
| `internal/internal/pipeline/` | 纯内存 Starlark 引擎 | 基于 `go.starlark.net` 的确定性多阶段解析与执行（严格 `guard* -> run* -> ... -> helper_*` 顺序）+ 2 个 Core 内部 `sys.*` Steps（`sys.list_pipelines` / `sys.emit_event`），**零磁盘/DB IO**。 | `pkg/gate`, `pkg/plugin`, `core`, `go.starlark.net` |
| `internal/pluginhost/` | 插件宿主与注册表 | 实现 `plugin.Host`、`plugin.Registrar`、重复插件校验、`Mount` 及内置插件按配置加载（`Registry`）。 | 仅依赖 `pkg/gate`、`pkg/plugin`、`plugins` 目录包、`internal/config` |
| `internal/supervisor/` | 后台协程托管层 | 托管单二进制模式下插件与服务端的后台循环与优雅退出。 | 仅标准库 |
| `plugins/auth/` | **内置 Auth/身份插件（薄适配层）** | 封装 `pkg/services/auth`，注册 `auth.verify`/`auth.me`/`auth.update` Steps。 | **仅依赖 `pkg/gate`、`pkg/plugin`、`pkg/services/auth`** |
| `plugins/env/` | **内置 Env Provider 插件** | 注册默认 `env` 命名空间的 `VarProvider` 与 `SecretProvider`。 | **仅依赖 `pkg/plugin`** |
| `plugins/http/` | **内置 HTTP 插件** | 注册 `http.request`/`http.get`/`http.post`/`http.put`/`http.delete`，在发起请求前按需解包 `SecretRef`/`SecretTemplate`。 | **仅依赖 `pkg/gate`、`pkg/plugin`** |
| `plugins/kv/` | **内置通用 KV 插件** | 自带独立 `kv.db`，注册 `kv.get`/`kv.set`/`kv.delete`，由 Starlark 自由组合去重、游标与幂等。 | **仅依赖 `pkg/gate`、`pkg/plugin`** |
| `plugins/work/` | **内置 Work/审批插件** | 自带独立 `works.db` 与自有 `Work` 领域模型，注册 `work.create`/`work.list`/`work.reply` 纯工单读写 Steps（由 Starlark 通过 `env.sys.emit_event` 编排唤醒 `ctx.wait_event("work.replied", ...)`）。 | **仅依赖 `pkg/gate`、`pkg/plugin`** |
| `plugins/cron/` | **内置 Cron 插件** | 自带独立 `cron.db`（记录创建者 `owner`），注册 `cron.create`/`cron.list`/`cron.delete`（删除强制校验归属），进程内直调 `Gate.Command()`。 | **仅依赖 `pkg/gate`、`pkg/plugin`** |
| `plugins/channel/` | **内置 Channel/通知插件（薄适配层）** | 封装 `pkg/services/channel`：始终先落本地 `inbox.db` 保证不丢消息，配置可选 `endpoint` 时尽力推送实时 SSE 通知；注册 `channel.send` 与 `inbox.list` Steps。 | **仅依赖 `pkg/gate`、`pkg/plugin`、`pkg/services/channel`** |
| `plugins/notify/` | **内置 Notify 连接器插件（薄适配层）** | 封装 `pkg/services/notify`：出站人审/Bot 推送、HMAC 回调验签，并用独立 `notify.db` 提供按 `actor_id` 隔离的 `notify.pull`；注册 `notify.send` / `notify.verify` / `notify.pull`。 | **仅依赖 `pkg/gate`、`pkg/plugin`、`pkg/services/notify`、`pkg/services/channel`** |
| `plugins/githubflow/` | **内置 GitHubFlow 连接器插件（薄适配层）** | 封装 `pkg/services/githubflow`：PR 防欺骗快照、Check Runs/Commit Statuses 汇总、合并前二次校验、Webhook 验签、审批锁，以及审批通过后的合并与发版；注册 `githubflow.pr` / `snapshot` / `ci` / `checks` / `verify_ready` / `get` / `accept` / `lock` / `approve` / `reject` / `execute` / `release` / `settle`，并由受管后台任务轮询放行工单。 | **仅依赖 `pkg/gate`、`pkg/plugin`、`pkg/services/githubflow`** |
| `internal/validate/` | **外置静态校验** | 只读检查 `config.yaml`、`*.star` 语法与已启用插件 step，并用 AST 扫描 `guard*` 是否调用 `env.auth.verify`（或文件含 `# botgate:allow-unauthenticated`）。不启动 Engine，不向 Core 引入鉴权。 | `internal/config` + `internal/internal/pipeline` + `go.starlark.net/syntax` |
| `cmd/botgate/` | **运维 CLI 入口** | 提供生产命令 `init` / `serve` / `validate` / `client`。对称 Token 管理在 `hbots token`，不进入本 CLI，也不进入 `internal/engine`。Demo 与 TUI 已迁至 `hbots`。默认鉴权守卫只存在于 `validate` / CI 静态检查层，微内核继续零鉴权。 | `internal/app` + `internal/validate` |
| `tests/` | **端到端集成测试** | 独立于 `internal/` 之外，装配真实插件验证同步/异步流水线、重启恢复、Cron、嵌套配额与动态密文撤销。 | `internal/engine` + `plugins/*` |

---

## 3. Starlark 编排与内置能力模型

### 3.1 `ctx`、`env` 与多阶段编排契约

每个 `*.star` 流水线包含顶层静态元数据声明 `pipeline(name=..., kind=..., mode=..., description=..., inputs=..., max_depth=..., max_calls=...)`（其中 `description` 为可选字段，供 TUI 提示、列表展示及后续 MCP Tool Schema 复用）和按源码书写顺序自动编排的顶层阶段函数。

* **严格顶层函数顺序与多阶段门禁**：
  * 顶层 `def` 必须严格遵循 **`guard* -> run* -> [guard* -> run* ...] -> [helper_* ...]`** 顺序（`guard`/`guard_*` 与 `run`/`run_*` 严格成对交替，`helper_*` 统一放文件末尾）；任何非法前缀或乱序在解析期直接报错。
  * **`kind="query"`** 必须恰好 1 对 `guard* -> run*`（两者均为只读同步：`guard*` 断言并显式 `return True`，`run*` 返回查询结果）；**`kind="command"`** 支持 1 对或多对 `guard* -> run*`。
  * **`guard_*` 严格 Fail-Closed**：自动收紧为只读+同步模式（隐藏写操作 Steps、`ctx.command`、`ctx.set_var`、`ctx.sleep`、`ctx.wait_event`）；提供 `ctx.assert(cond, msg="")`，且**必须显式 `return True`** 才放行，否则直接熔断并返回 `ErrGuardDenied`（HTTP 403），引擎自动记录结构化 `[audit]` 日志。
  * **异步前置预检**：`mode="async"` 流水线在受理前，先同步跑完第 1 个 `guard*` 阶段，通过后携带其写入的 `vars.runner` 与 `secrets.runner` 创建异步 Run 并返回 `202 Accepted`。
* **`ctx`（Core 原语，按 `(kind, mode)` 与阶段类型裁剪）**：
  * 只读属性（`vars.sys` 语法糖）：`ctx.run_id`、`ctx.pipeline`、`ctx.stage`
  * 通用能力：`ctx.assert(cond, msg="")`、`ctx.log(msg)`、`ctx.var(...)`、`ctx.secret(...)`、`ctx.secret_format(tpl, *refs)`
  * Run 级变量写入（**仅 `command` 的 `run_*` 阶段提供**）：`ctx.set_var(key, val)` 写入 `vars.runner`
  * 流水线组合：
    * `ctx.query(pipeline, inputs={}, secrets=None)`（所有流水线与 `guard_*` 可用）：同步调用目标 `query` 流水线并返回其 `output`；
    * `ctx.command(pipeline, inputs={}, secrets=None)`（**仅 `kind="command"` 的 `run_*` 阶段提供**）：调用目标 `command` 流水线，同步子流水线返回 `{"run_id", "status": "completed", "output"}`，异步子流水线返回 `{"run_id", "status": "pending"}`。
    * 默认自动透传当前 `secrets.runner` 供子流水线 `guard_*` 验签，也可显式传白名单列表 `secrets=["key"]`（或 `secrets=[]` 全裁）在派生时做精准权限裁切，脚本无法伪造新凭证；`inputs` 强制脱敏（禁止 `SecretRef` 混入普通参数）。
  * 持久化挂起（**仅 `mode="async"` 的 `run_*` 阶段提供**）：`ctx.sleep(duration)`、`ctx.wait_event(event, match_key="", timeout="")`
* **命名空间模型（Runner 自管 vs 插件懒加载）**：
  * **Runner 自管三空间（随 Run 生灭，跨重启持久化重放）**：
    * `vars.sys`（只读系统元数据：`run_id`、`pipeline`、`stage`）；
    * `vars.runner`（`run_*` 与 Step 可写的跨阶段普通变量表，如认证插件写入的 `actor_id`）；
    * `secrets.runner`（入口凭证/签名 + 受信任 Go Step 写入的凭证表，脚本只读不透明 `SecretRef` 句柄，外部 Step 执行前解包，异步可落盘留审计）。
  * **Plugin 注入空间（`vars.<plugin>` / `secrets.<plugin>`）**：按需懒加载求值，支持外部系统在流水线挂起中途实时吊销凭证。
* **统一调用配额（`CallBudget` / `DeriveCall`）**：
  * `Engine` 入口自动在 Go `context.Context` 上初始化或继承 `CallBudget`（系统默认底线 `MaxDepth = 8`、`MaxCalls = -1`，`-1` 表示不限制）；流水线可通过 `max_depth` / `max_calls` 收紧上限，但不能突破系统底线。
  * 所有向下派发（`ctx.query`、`ctx.command`、`env.*` / `env.call` 以及插件内部沿用 `ctx` 回调 `Gate`）统一走 `DeriveCall(ctx)`，`Depth` 按值派生防一切直接或跨插件递归环，`Calls` 共享计数限制总扇出；跨异步边界通过 `CallBudgetSnapshot` 持久化透传。
* **`env`（动态挂载的外部 Bindings，按插件 `StepCapabilities` 与 `(kind, mode)` 过滤）**：
  * `env.call(action, **kwargs)` 及自动命名空间 `env.http.*`、`env.kv.*`、`env.work.*`、`env.channel.*`、`env.cron.*` 等。
  * 插件通过实现 `StepCapabilityProvider` 自主声明每个 Step 的 `ReadOnly`（是否允许 `query` 调用）与 `Modes`（`StepSync` / `StepAsync` / `StepBoth`）；`query` 流水线仅能看到和调用只读 Step（如 `env.kv.get`、`env.http.get`、`env.work.list`）。

### 3.2 Core 内部 Steps 与标准 `.star` 流水线一览

Core 不再内置可匿名直调的系统流水线，仅暴露内部 Steps `env.sys.list_pipelines` 与 `env.sys.emit_event`（受 `StepCapabilities` 约束，`sys.emit_event` 仅限非只读 `run_*` 阶段），所有外部入口统一通过 `*.star` 显式声明 `guard_*` 门禁：

| 流水线名 | 调用的核心 Steps | Kind | 用途与门禁策略 |
| :--- | :--- | :--- | :--- |
| `pipeline.list` | `env.sys.list_pipelines` | Query | 认证后列出已加载的全部流水线元数据 |
| `webhook.emit` | `env.sys.emit_event` | Command (Sync) | 仅允许具备 `webhook` 角色的身份，且强制校验事件名以 `webhook.` 开头 |
| `auth.me` / `auth.update` | `env.auth.me` / `env.auth.update` | Query / Command | 查询或更新当前凭证对应的身份信息（`auth.verify` Step 供 `guard_*` 调用） |
| `work.list` / `work.reply` | `env.work.list` / `env.work.reply` + `env.sys.emit_event` | Query / Command | 查询待办工单、提交回复并通过 `env.sys.emit_event("work.replied", ...)` 唤醒工作流 |
| `inbox.list` | `env.inbox.list` | Query | 拉取当前 Agent 的收件箱历史消息 |
| `notify.send` / `notify.pull` / `notify.verify` | `env.notify.*` | Command / Query | 出站人审或 Bot 通知、按身份拉取 Notify 收件箱、校验回调签名 |
| `githubflow.pr` / `githubflow.snapshot` / `githubflow.ci` / `githubflow.checks` / `githubflow.verify_ready` / `githubflow.get` | `env.githubflow.*` | Query | 读取已钉死仓库的 PR 快照与检查结论、合并前二次校验，或按 `flow_id` 查看审批锁 |
| `github.release` | `env.githubflow.release` | Command | 受理已钉死仓库的 PR 放行，立即返回 `flow_id`，后台轮询 Check Runs |
| `githubflow.lock` / `approve` / `reject` / `execute` / `accept` | `env.githubflow.*` | Command | 写入审批锁、批准后二次校验并静默合并、驳回并通知 Bot、按锁定 SHA 合并或发版、校验 GitHub Webhook |
| `cron.create` / `cron.list` / `cron.delete` | `env.cron.*` | Command / Query | 动态管理 Cron 定时调度（`cron.delete` 校验创建者 `owner` 归属） |

---

## 4. 物理隔离的多 SQLite 持久化与重启无损恢复

Core 与各独立 Binding 各自维护独立 SQLite（全部 WAL 模式、`MaxOpenConns(1)`、`busy_timeout=5000`），彻底避免写锁竞争与表结构耦合：

1. **Core 业务库 `./data/botgate.db`**：**仅 `runs` 1 张表**（零用户/鉴权表）。
2. **Core 工作流库 `./data/workflows.db`**（`cschleiden/go-workflows/backend/sqlite`）：
   * 持久化记录每个异步工作流的 Event History、Timer、Signal、启动时的脚本快照、`vars.runner`/`secrets.runner` 以及 `event_watches` 路由索引。
   * **单二进制重启即恢复配置**：`SingleWorkerMode: true` + `WithWorkerName("botgate-main")` + `WithStickyTimeout(0)`，进程重启后毫秒级接管所有挂起中的 `sleep` 与 `wait_event` 工作流。
3. **插件独立库**（按挂载启用）：`./data/auth.db`、`./data/works.db`、`./data/inbox.db`、`./data/notify.db`、`./data/githubflow.db`、`./data/kv.db`、`./data/cron.db`。

---

## 5. 2B 与后续演进扩展点

* **`PipelineStore`**：本地目录 `FSPipelineStore` → SQLite / Postgres / Git 仓库 / S3
* **`plugins/auth`（`IdentitySource`）**：本地 Bot Token → 企业 OAuth2 / OIDC / JWT 外部身份源
* **`ValueProvider`（Vars / Secrets）**：`plugins/env` → 1Password / HashiCorp Vault / AWS Secrets Manager / KMS
* **`Workflow` 执行器**：`go-workflows` + SQLite → Temporal 集群
* **企业基础设施插件**：按需挂载 `sql`、`jira`、`feishu`、`slack`、`mcp`、Docker/KVM Runner，脚本层通过 `env.<ns>.<op>` 统一编排。
