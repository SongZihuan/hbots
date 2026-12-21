# BotGate

**面向 Cloud Bot / AI Agent 的零密钥带外网关与确定性流水线底座。**

> 别再把真实密钥塞进 Agent 的环境变量里，也别再让常驻 Bot 靠烧 Token 跑定时轮询。

BotGate 是一个用 Go 编写的单二进制、零外部依赖的轻量级基础设施。它把 AI Bot 与人类操作者统一抽象为 **`Agent`**，像企业 OA 管理员工一样管理它们的权限与协作边界：每个 Agent 物理上接触不到任何第三方真实密钥；所有的外部写操作、定时监控、Webhook 过滤、跨天等待与带外协同审批，全部交由网关的 **Starlark 确定性流水线 + `go-workflows` 持久化运行时** 带外执行，只在真正需要思考或决策时才异步唤醒对应 Agent。

---

## 为什么需要 BotGate？

1. **黑盒环境的密钥悖论**
   传统的环境变量注入假设运行环境可信；但在 Prompt Injection 面前，Agent 所在环境随时可能失控。BotGate 让 Agent 物理上零第三方密钥，仅持有身份 `AGENT_TOKEN`；脚本层只能拿到不透明 `SecretRef` 句柄，真实明文仅在网关 Binding 发起外部请求时带外解包。
2. **极高的唤醒与空转成本**
   让 Agent 直接轮询 Cron 或 Webhook，95% 的 Token 都浪费在“没有变化，继续睡”。BotGate 把抓取、状态比对（`env.kv`）和过滤下沉为确定性 0-Token 哨兵，只有发生实质变化才唤醒 Agent。
3. **单次同步会话的局限**
   真实业务充满跨天等待与人机协同（如“3 天后跟进客户，期间客户回复则取消”或“大额操作先挂起等主管审批”）。BotGate 原生提供持久化 `ctx.sleep` 与 `ctx.wait_event`，进程重启毫秒级无损续跑。

---

## 核心设计理念

* **极简微内核 + CF Workers 风格 Bindings**：Core 零用户/零鉴权概念，仅维护 **1 张 `runs` 表**、2 个入方向原语（`Command` / `Query`）和 2 个持久化挂起原语（`ctx.sleep` / `ctx.wait_event`）。身份认证（`plugins/auth`）、工单审批（`plugins/work`）、消息收件箱（`plugins/channel`）、出站通知（`plugins/notify`）、GitHub 连接器（`plugins/githubflow`）、定时调度（`plugins/cron`）、通用键值（`plugins/kv`）、HTTP 连接器（`plugins/http`）均作为独立插件按需挂载。
* **Starlark 确定性编排（`def run(ctx, inputs, env)`）**：基于 `go.starlark.net`（类 Python 确定性沙箱，无 `while` / `random` / `time` / 本地 IO），人类与 AI Agent 均极易读写；`ctx`（Core 原语）与 `env`（外部 Bindings）命名空间物理隔离，永不冲突。
* **显式 `kind` × `mode` 声明与能力裁剪**：`kind` 区分有无副作用（`"query"` / `"command"`），`mode` 区分同步返回（`"sync"`）与异步受理（`"async"`）。`query` 必须同步且仅能调用插件声明为只读的 Steps；`command` 必须显式声明 `sync` 或 `async`，同步流水线不暴露 `ctx.sleep`/`ctx.wait_event` 及仅限异步的插件 Steps，异步流水线交由 `go-workflows` 持久化托管并返回 `202 Accepted` + `run_id`。
* **多阶段 Fail-Closed 门禁与 Run 级命名空间**：严格按源码顺序编排 `guard* -> run* -> ... -> helper_*`（`guard*` 只读断言且必须显式 `return True` + `ctx.assert`，异步流水线在返回 `202` 前同步跑完前置门禁）；入口 Token/签名直接注入 `secrets.runner`，内置 `vars.sys` / `vars.runner` / `secrets.runner` 随 Run 持久化，同时支持插件注入懒加载、可中途实时吊销的外部 `vars.*` / `secrets.*`。
* **可插拔多源身份（`plugins/auth`）**：身份认证完全下沉为独立插件（自带 `auth.db`，按 `(source, external_id)` 去重留痕），支持本地 Bot Token 与企业 OIDC/SSO 外部身份源自由组合，Core 零感知。
* **流水线互调与统一递归/扇出保护**：支持通过 `ctx.query(name, inputs)` 与 `ctx.command(name, inputs)` 组合调用其他流水线（`query` 禁止 `ctx.command`、权限沿用 `Caller`、禁止跨流水线透传 `SecretRef`）；所有向下派发（子流水线与 `env.*` Steps）统一经由 `CallBudget` 派生链控制深度与次数上限（`max_depth` / `max_calls`，只收紧不突破系统底线）。
* **存储无关的 `PipelineStore` 端口**：默认从本地 `pipelines/*.star` 加载，企业可无缝替换为数据库、Git 或对象存储。

---

## 核心交互接口（极简 2 原语）

| 核心接口 | 用途 |
| :--- | :--- |
| `POST /v1/command` | 执行有副作用或异步的 Command 流水线（业务 `*.star`，或 `webhook.emit`、`auth.update`、`work.reply`、`cron.create` 等）。 |
| `POST /v1/query` | 执行只读、无副作用的 Query 流水线（始终同步返回，如 `pipeline.list`、`auth.me`、`work.list`、`inbox.list`、`notify.pull`、`githubflow.pr`、`cron.list`）。 |

> Demo 外围配套设施（默认监听 `:8081`，按路径前缀隔离，独立于 Core `:8080`）：`GET /channel/sse`（SSE 实时推送）、`POST /webhook/{event}`（外部 Webhook 网关，支持 HMAC-SHA256 验签并携网关 Token 转调 Core 的 `Command("webhook.emit")`）。

---

## 内置示范流水线（Starlark `*.star`）

执行 `hbots demo server init` 后会在 `./.botgate-demo/pipelines/` 生成以下示范流水线：

### 1. 审批待办 + 持久化挂起（`pipelines/send-notice.star`）
```python
pipeline(
    name = "send-notice",
    kind = "command",
    mode = "async",
    inputs = {"to": "string", "subject": "string", "body": "string"},
)

def guard_request(ctx, inputs, env):
    env.auth.verify(
        token = ctx.secret("runner", "token"),
        allowed = ["sales-bot", "ops-lead"],
    )
    ctx.assert(inputs.get("to") != "", "missing recipient")
    return True

def run_request(ctx, inputs, env):
    actor = ctx.var("runner", "actor_id")
    prompt = "Actor [%s] 申请发送通知给 %s，主题：%s" % (actor, inputs["to"], inputs["subject"])
    w = env.work.create(
        assignee = "ops-lead",
        prompt = prompt,
        fields = {"decision": "string", "comment": "string"},
        timeout = "2h",
    )
    env.channel.send(to = "ops-lead", kind = "work_assigned", payload = {"work_id": w["work_id"], "prompt": prompt})

    reply = ctx.wait_event(event = "work.replied", match_key = w["work_id"], timeout = "2h")
    if reply == None:
        env.channel.send(to = actor, kind = "run_failed", payload = {"error": "approval timed out"})
        return {"status": "timed_out"}

    if reply.get("decision") != "approve":
        env.channel.send(to = actor, kind = "run_cancelled", payload = {"reason": "rejected", "reply": reply})
        return {"status": "rejected"}

    comment = reply.get("comment", "")
    ctx.log("[DELIVERED] to=%s subject=%s note=%s" % (inputs["to"], inputs["subject"], comment))
    env.channel.send(to = actor, kind = "run_completed", payload = {"reason": "notice_delivered", "comment": comment})
    return {"status": "delivered", "comment": comment}
```

### 2. 带条件取消的未来等待（`pipelines/conditional-followup.star`）
```python
pipeline(
    name = "conditional-followup",
    kind = "command",
    mode = "async",
    inputs = {"wait_duration": "string", "thread_id": "string"},
)

def guard(ctx, inputs, env):
    env.auth.verify(
        token = ctx.secret("runner", "token"),
        allowed = ["sales-bot"],
    )
    return True

def run(ctx, inputs, env):
    actor = ctx.var("runner", "actor_id")
    evt = ctx.wait_event(
        event = "webhook.customer_replied",
        match_key = inputs["thread_id"],
        timeout = inputs["wait_duration"],
    )
    if evt != None:
        env.channel.send(to = actor, kind = "run_cancelled", payload = {"reason": "cancelled_by_event", "event": evt})
        return {"status": "cancelled"}

    env.channel.send(to = actor, kind = "run_triggered", payload = {"reason": "timeout_reached"})
    return {"status": "triggered"}
```

### 3. 确定性 0-Token 哨兵（`pipelines/watch-github-release.star`）
```python
pipeline(
    name = "watch-github-release",
    kind = "command",
    mode = "async",
    inputs = {"repo": "string"},
)

def guard(ctx, inputs, env):
    env.auth.verify(
        token = ctx.secret("runner", "token"),
        allowed = ["sales-bot", "ops-lead"],
    )
    return True

def run(ctx, inputs, env):
    actor = ctx.var("runner", "actor_id")
    repo = inputs["repo"]
    resp = env.http.get(url = "https://api.github.com/repos/%s/releases/latest" % repo)
    tag = resp["json"]["tag_name"]

    cursor_key = "gh_release_%s" % repo
    prev = env.kv.get(key = cursor_key)
    if prev.get("found") and prev.get("value") == tag:
        return {"changed": False, "tag": tag}

    env.kv.set(key = cursor_key, value = tag)
    env.channel.send(to = actor, kind = "new_release", payload = {"tag": tag})
    return {"changed": True, "tag": tag}
```

---

## 生产环境 CLI

生产入口与 Demo 隔离。`botgate init` 会创建独立工作区（默认 `./.botgate/`），写入相对路径的 `config.yaml`、数据目录与带 `env.auth.verify` 的起步流水线，并随机签发一枚初始 Token。配置与示例中不含硬编码明文密钥；明文 Token 只在签发当时打印一次。

```bash
make test && make build

# 初始化生产工作区（随机凭证，仅显示一次）
./bin/botgate init --dir ./.botgate

# 离线校验配置与流水线（失败时非 0 退出）
./bin/botgate validate -c ./.botgate

# 启动核心 HTTP 服务与插件宿主；SIGINT/SIGTERM 触发优雅关闭
# 可加 --validate 做启动前预检
./bin/botgate serve -c ./.botgate/config.yaml --validate

# 身份 Token 管理（列表只输出脱敏元信息）
./bin/botgate token issue  -c ./.botgate --subject ops --scope human
./bin/botgate token list   -c ./.botgate
./bin/botgate token revoke -c ./.botgate --id <token_id>
./bin/botgate token delete -c ./.botgate --id <token_id>

# 生产 HTTP 客户端（面向运维脚本与 Agent；stdout 为 JSON）
export BOTGATE_URL=http://127.0.0.1:8080
export BOTGATE_TOKEN=<token>
./bin/botgate client health
./bin/botgate client query pipeline.list
./bin/botgate client query auth.me --input '{}'
./bin/botgate client command notify.send --input '{"to":"ops","text":"hello"}'
./bin/botgate client command notify.send --input-file ./inputs.json
```

`botgate client` 只读取 `--url` / `--token` / `--timeout` 与环境变量 `BOTGATE_URL` / `BOTGATE_TOKEN`，不读取 `~/.hbots/` 等人类端配置，也不提供交互向导。`query` 与 `command` 必须提供非空 Token；缺失 Token、非 2xx 响应或非法 JSON 输入都会非 0 退出。错误信息不会回显 Token 明文。

仓库内唯一工作区模板位于 `botgate/cmd/botgate/workspace/`，可供本地与 CI 执行 `botgate validate -c cmd/botgate/workspace`。`botgate init` 会把同一套模板写入生产工作区。Notify 插件的配置、Steps 与流水线示例见 [`plugins/notify/README.md`](plugins/notify/README.md)。GitHubFlow 插件见 [`plugins/githubflow/README.md`](plugins/githubflow/README.md)。

### 默认鉴权守卫（`botgate validate` / CI）

Core 继续保持零用户、零鉴权。身份核验仍由流水线 `guard_*` 调用 `env.auth.verify` 完成。为避免新流水线漏写鉴权后被直接用于生产，**默认鉴权守卫放在外置静态检查层**（`botgate validate` 与 GitHub CI），不进入 `internal/engine` / `pkg/core` 运行时。

规则：

1. 只读校验配置、`*.star` 语法、`pipeline(...)` 元数据，以及脚本引用的 step 是否属于已启用插件（含 Core 内置 `sys.*` / `log`）。
2. 静态扫描每个 `guard` / `guard_*` 函数：未调用 `env.auth.verify`（含 `env.call("auth.verify", ...)`）时，校验失败。
3. 公开流水线必须在文件中显式标注豁免注释：

```python
# botgate:allow-unauthenticated
pipeline(
    name = "health-public",
    kind = "query",
)
```

4. `botgate validate` 失败时返回非 0，并用中文指出流水线与缺失项。`botgate serve --validate` 会在启动前执行同一套预检。
5. 含 `env.auth.verify` 的流水线，以及带豁免注释的公开流水线，均可通过校验。Demo 入口不受影响。

---

## 快速开始

BotGate CLI 只保留运维入口：`init` / `serve` / `validate` / `token` / `client`。交互式 Demo 与 TUI 已迁至 [HBots](../hbots/README.md) 的 `hbots demo`。

```bash
make test && make build
./bin/botgate --help
./bin/botgate validate -c cmd/botgate/workspace
```

### 用 HBots 体验 Demo

```bash
# 在仓库 hbots/ 目录
go run ./cmd/hbots demo
go run ./cmd/hbots demo server init
go run ./cmd/hbots demo server run
go run ./cmd/hbots demo client me --as bot
```

---

## 演进路线（Roadmap）

* **Phase 1 (v0.1 MVP)**：极简微内核 Core + Starlark 确定性编排 + `go-workflows` 持久化运行时 + 9 个内置基础设施插件（`auth`/`env`/`http`/`kv`/`work`/`cron`/`channel`/`notify`/`githubflow`）+ HTTP API / CLI。
* **Phase 2 (生态与控制面)**：MCP Server 封装、Webhook 双向签名与重试、数据库/Git 版 `PipelineStore`、团队 RBAC 与控制面。
* **Phase 3 (企业级 2B)**：对接企业 OAuth2/OIDC 与 Vault/1Password、企业 IM/工单连接器、异构算力池 Runner（Docker / KVM）。
