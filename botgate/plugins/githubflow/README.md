# GitHubFlow 插件

`plugins/githubflow` 是 `pkg/services/githubflow` 的薄插件壳，向 Starlark 暴露 PR/CI 只读查询、Webhook 验签、审批锁，以及审批通过后的合并与发版。微内核 `internal/engine` 与 `pkg/gate` 不感知用户、鉴权或 GitHub 实现。

## 注册的 Steps

| Step | 只读 | 作用 |
| :--- | :--- | :--- |
| `env.githubflow.pr` / `env.githubflow.snapshot` | 是 | 直接从 GitHub 读取 PR 防欺骗快照：仓库、编号、标题、链接、`state`/`draft`、`head_sha`、分支、改动规模与可合并状态。插件 Step 对公开仓库可不传 Token；默认工作区与 Demo 模板会传入 `GITHUB_TOKEN` |
| `env.githubflow.ci` / `env.githubflow.checks` | 是 | 汇总 Check Runs 与 Commit Statuses，返回 `pending` / `passed` / `failed`。显式传入 `head_sha` 时始终查询该 SHA；仅在未传 `head_sha` 时回退到 PR 当前 head。0 个检查视为 `pending`，不会误判放行。默认工作区与 Demo 模板会传入 `GITHUB_TOKEN` |
| `env.githubflow.verify_ready` | 是 | 按预期 `expected_head_sha` 重新拉取快照与检查结论，返回 `sha_changed` / `merge_conflict` / `mergeability_unknown` / `checks_failed` / `checks_pending` / `pr_not_open` / `pr_draft` 等原因码 |
| `env.githubflow.get` | 是 | 按 `flow_id` 读取审批锁与当前状态 |
| `env.githubflow.accept` | 否 | 用 `SecretRef` 解包 webhook secret，校验 `X-Hub-Signature-256`，并按 `delivery_id` 幂等落库 |
| `env.githubflow.lock` | 否 | 写入审批锁，锁定仓库、PR 号、精确 `head_sha` 与目标环境或发版 tag |
| `env.githubflow.approve` / `env.githubflow.reject` | 否 | 仅允许把 `pending` 流转为 `approved` / `rejected`。示例流水线要求调用方具备 `ops-approver` 或 `admin` 角色 |
| `env.githubflow.execute` | 否 | 传统审批锁在 `approved` 时按锁定 SHA 合并或发版；当前 SHA 不一致则拒绝。`github.release` 自动结算工单禁止走此入口，必须经 `githubflow.settle` 做 `VerifyReady` |
| `env.githubflow.release` | 否 | 受理 PR 放行：写入 `polling` 工单并立即返回 `flow_id`。后台按 `poll_interval` / `poll_timeout` 轮询当前 `head_sha` 的检查与可合并性 |
| `env.githubflow.settle` | 否 | 审批通过后用锁定 SHA 执行 `VerifyReady`；通过则合并，失败则标记 `failed` 并通知 Bot |

GitHub Token 与 webhook secret 只接受 `SecretRef` 标记，明文入参直接拒绝。返回值、日志与持久化数据不含 Token 明文。`api_base_url` 只读取插件配置，默认 `https://api.github.com`；流水线与调用方都不能改写出站地址。

## 配置

```yaml
plugins:
  githubflow:
    enabled: true
    config:
      db_path: ./data/githubflow.db
      api_base_url: ""          # 留空则使用 https://api.github.com；仅运维配置，禁止流水线覆盖
      poll_interval: 15s        # Check Runs 轮询间隔
      poll_timeout: 30m         # 轮询超时后以 poll_timeout 通知 Bot
      approver_target: human-approver
```

不要把 GitHub Token 或 webhook secret 写进仓库或 `config.yaml`。进程启动前导出环境变量即可：

```bash
export GITHUB_TOKEN='replace-with-local-dev-token'
export GITHUB_WEBHOOK_SECRET='replace-with-local-dev-secret'
```

工作区与 Demo 示例流水线把 `owner` / `name` 钉在脚本内（默认 `example/demo`），只从 inputs 读取 `pr_number`、`head_sha`、`flow_id` 等业务参数，避免调用方改仓库或透传外部 URL。接入真实仓库时，请先改这些钉死字段。`githubflow.pr` / `githubflow.ci` / `githubflow.execute` 均通过 `ctx.secret("env", "GITHUB_TOKEN")` 传入 Token：私有仓库必须导出 `GITHUB_TOKEN`，公开仓库在模板路径下同样需要该环境变量；插件 Step 本身仍允许公开仓库省略 Token。`githubflow.approve` / `githubflow.reject` / `githubflow.execute` 仅允许 `ops-approver` 或 `admin` 角色，普通 Bot 与 webhook 身份不能自批或直接合并。

## 流水线示例

只读查询（query）：

```python
return env.githubflow.ci(
    owner = "example",
    name = "demo",
    pr_number = inputs["pr_number"],
    token = ctx.secret("env", "GITHUB_TOKEN"),
)
```

写入审批锁（command）：

```python
return env.githubflow.lock(
    owner = "example",
    name = "demo",
    action = "merge",
    pr_number = inputs["pr_number"],
    head_sha = inputs["head_sha"],
    environment = inputs.get("environment", ""),
)
```

审批通过后执行（command）：

```python
return env.githubflow.execute(
    flow_id = inputs["flow_id"],
    token = ctx.secret("env", "GITHUB_TOKEN"),
    merge_method = inputs.get("merge_method", "squash"),
)
```

Webhook 入站（command）：

```python
return env.githubflow.accept(
    secret = ctx.secret("env", "GITHUB_WEBHOOK_SECRET"),
    payload = inputs["payload"],
    signature = inputs["signature"],
    event = inputs["event"],
    delivery_id = inputs["delivery_id"],
)
```

工作区模板与 Demo 工作区均提供 `github.release` 以及 `githubflow.pr` / `ci` / `get` / `lock` / `approve` / `reject` / `execute` / `accept`。`githubflow.snapshot` / `checks` / `verify_ready` 为只读 Step。

`github.release` 只接受 `pr_number` 与可选 `merge_method`（`merge` / `squash` / `rebase`），仓库 `owner` / `name` 钉在脚本内。调用后立即返回 `flow_id`，Agent 无需等待 CI。检查仍为 `pending` 或 `mergeability_unknown` 时继续等待且不通知人类；失败、超时、草稿、非打开或冲突时通过 `notify` 通知触发 Bot。全绿后锁定 SHA，并向审批人推送网关直接从 GitHub 拉取的防欺骗工单。`githubflow.approve` 会二次校验后静默合并，成功不通知 Bot；SHA 变化、冲突或检查异常以及 `githubflow.reject` 都会把结构化原因推回 Bot。
