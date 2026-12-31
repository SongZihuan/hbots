---
name: hbots-bot-access
description: 通过 MCP（Streamable HTTP）接入已运行的 hbots 实例，以受控流水线的方式提交动作，高风险动作进入人工审批后再执行。适用于任何支持 MCP 的 AI Bot 或编码 Agent。
---

# 接入 hbots（Bot 接入说明书）

本文面向任意支持 MCP（Streamable HTTP）的 AI Bot 或编码 Agent，说明如何接入一个已经运行的 `hbots` 实例。服务端的安装与启动见 [INSTALL.md](./INSTALL.md)。

hbots 不接管 Bot 的推理。Bot 只通过两个通用 MCP 工具（`query` 与 `cmd`）调用服务端已加载的流水线；真实密钥、审批卡点与审计都在服务端完成。

## 一、接入信息（由人类管理员提供）

| 项 | 值 |
| --- | --- |
| MCP 端点 | `POST http://127.0.0.1:8080/mcp`（地址以服务端 `server.http.addr` 为准，路径固定为 `/mcp`） |
| 鉴权 | `Authorization: Bearer <bot_token>`（也兼容 URL 查询参数 `?token=<bot_token>`，但不推荐，易进入日志） |
| 传输 | Streamable HTTP，JSON-RPC 2.0；`Accept` 仅含 `text/event-stream` 时以 SSE 单事件返回，否则返回 JSON |
| 协议版本 | `2025-11-25` |

`<bot_token>` 由管理员用 `hbots ops auth user create --name <名称> --role bot` 与 `hbots ops auth user issue-token <user_id>` 签发，明文只显示一次。Bot 应把它放进自己的密钥存储，不要写入日志、提示词或代码库。

通用 MCP 客户端配置示意（字段名因客户端而异）：

```json
{
  "url": "http://127.0.0.1:8080/mcp",
  "headers": { "Authorization": "Bearer <bot_token>" }
}
```

### MCP OAuth 2.1 多账户接入（可选）

支持 OAuth 2.1 的 MCP 客户端也可直接连接 `https://hbots.example.com/mcp`，通过标准自动发现与浏览器授权接入（与静态 Bearer / `?token=` 并存）：

1. 服务端前需部署 HTTPS 反向代理，并可在服务端 `config.yaml` 中设置 `server.http.public_url: "https://hbots.example.com"` 固定对外来源。
2. 管理员通过 `hbots ops auth oauth grant <user_id_or_name>` 为目标用户远程签发一次性授权码（也可用 `hbots ops auth oauth list-sessions` / `revoke-session` 管理活跃会话）。
3. 客户端自动发现 `/.well-known/oauth-protected-resource/mcp`、`/.well-known/oauth-authorization-server` 并跳转浏览器至 `/oauth/authorize` 完成授权，随后通过 `/oauth/token`（PKCE S256 与 Refresh Token 轮换）与 `/oauth/revoke` 管理令牌生命周期。
4. OAuth 令牌仅可用于执行面（`/mcp`、`/v1/command`、`/v1/query`），不能访问 `/v1/ops/*` 管理接口；账号冻结或吊销后令牌立即失效。

## 二、会话流程

1. `initialize`：服务端在响应头返回 `MCP-Session-Id`。
2. 之后所有请求都必须携带 `MCP-Session-Id`，否则返回 HTTP 400；会话空闲 30 分钟过期，过期后重新 `initialize`。
3. `tools/list`：发现可用的流水线。
4. `tools/call`：调用 `query` 或 `cmd`。
5. 结束时可 `DELETE /mcp`（带 `MCP-Session-Id`）释放会话。

其他行为：`GET /mcp` 返回 405（不提供 SSE 监听）；缺少 Token 返回 401；Token 无效返回 401，权限不足返回 403。

## 三、暴露的 MCP 工具

服务端只暴露两个工具，不为每条流水线单独建工具：

| 工具 | 用途 | 适用流水线类型 |
| --- | --- | --- |
| `query` | 只读查询，如身份、通知收件箱 | `query` |
| `cmd` | 有副作用的命令，如提交交付请求 | `command` |

两个工具的入参结构相同：

```json
{
  "name": "cmd",
  "arguments": {
    "pipeline": "github.pr.submit",
    "inputs": { "repo": "owner/repo", "pr_number": 1, "head_sha": "<head_sha>" }
  }
}
```

- `pipeline`（必填）：流水线名称。`tools/list` 返回的每个工具描述里，`inputSchema.properties.pipeline.enum` 列出了该类（query / command）的全部流水线。
- `inputs`（可选对象）：流水线入参，字段以各流水线声明为准。
- 用错工具（对 `command` 流水线调 `query`，或反之）会返回 `isError: true`。

**返回结构**：`result.content[0].text` 是一段 JSON 字符串，解析后为：

```json
{ "run_id": "...", "status": "completed", "output": { } }
```

`status` 取值：`pending`、`running`、`waiting`、`completed`、`cancelled`、`failed`。`output` 是流水线返回的对象。业务错误（流水线不存在、守卫拒绝、入参校验失败等）以 `isError: true` 与错误文本返回，不是 JSON-RPC 错误。

### 可见性

`tools/list` 只按流水线类型（query / command）列出流水线，不在暴露层按角色过滤。是否有权调用由各流水线自身的 `guard` 在执行时校验，无权调用会返回 `isError: true` 与守卫拒绝信息。例如 `github-pr-triage` 模板中，Bot 调用仅限 `admin` 的 `ticket.*` 会被 guard 拒绝。

## 四、样板流水线：`github-pr-triage`

模板见 [templates/github-pr-triage/README.md](./templates/github-pr-triage/README.md)。Bot 常用的三条：

| 流水线 | 工具 | 说明 |
| --- | --- | --- |
| `auth.me` | `query` | 返回当前身份与角色，用来自检 Token 是否有效 |
| `github.pr.submit` | `cmd` | 提交 PR 交付请求，服务端登记轮询任务 |
| `notify.pull` | `query` | 拉取收件箱回执，可选入参 `to` |

`github.pr.submit` 必填入参：`repo`（`owner/name`）、`pr_number`（正整数）、`head_sha`。可选入参包括 `max_auto_merge_lines`、`sensitive_paths`、`poll_interval`、`merge_method`、`approval_timeout`、`approver_role`、`notify_to`，默认值见模板 README。

同步返回（`status: completed`）只表示**请求已被接受**，不代表 PR 已合并：

```json
{ "accepted": true, "job_name": "github-pr-triage:owner/repo#1:<head_sha>", "repo": "owner/repo", "pr_number": 1, "head_sha": "<head_sha>", "poll_interval": "30s", "notify_to": "user:<bot_user_id>" }
```

## 五、高风险动作与人工审批

流水线可以在执行中途挂起，等待人类审批。在本模板里：

1. 提交后，网关自行轮询 GitHub，并按风险分流：Checks 失败或有未解决审查讨论则退回；全绿且低风险则自动合并；全绿但变更较大或命中敏感路径，则**创建审批工单**并通知 `role:admin`，对应流水线 `github.pr.approval_merge` 进入等待状态。
2. **Bot 不会在 `github.pr.submit` 的返回里看到审批状态**，因为提交本身是同步接受。审批进展与结果统一通过收件箱回执获得：Bot 反复调用 `query` 工具的 `notify.pull`，读取回执事件。
3. 人类管理员在 `hbots client tui` 中批准或驳回；Bot 无权也无法调用 `ticket.*`。

`notify.pull` 可能收到的回执类型：

| 回执 | 含义 |
| --- | --- |
| `pr.triage.returned` | Checks 失败或存在未解决审查，已退回，Bot 应修复后用新的 `head_sha` 重新提交 |
| `pr.triage.merged` | 已合并（`auto_merged: true` 为自动合并，`false` 为审批后合并或已被合并） |
| `pr.triage.merged_different_sha` | 目标已用不同 SHA 合并 |
| `pr.triage.merge_rejected` | 审批通过后 `head_sha` 已变化，拒绝合并（`reason: "head_sha_changed"`） |
| `pr.triage.approval_rejected` | 人类驳回，流程结束 |
| `pr.triage.approval_timeout` | 审批等待超时仍无结果，需由人类跟进；Bot 不要自行重试或绕过 |
| `pr.triage.merge_failed` | 调用 GitHub 合并接口失败（payload 含 `http_status`、`message`），且复查确认并非已被合并 |
| `pr.triage.closed` | 轮询时发现 PR 已关闭但未合并（`state` 为当前状态），不再继续处理 |

各回执的具体字段以收到的 JSON 为准。

### 出站 Webhook 推送（可选）

除了由 Bot 轮询 `notify.pull`，人类管理员还可以通过 Ops CLI 配置按目标（`user:<id>`、`role:<role>` 或 `*`）匹配的出站 Webhook，将通知主动推送到接收端。发给 `role:<name>` 的消息会按发送时的活跃角色成员展开到各成员自己的收件箱，并投递到这些成员的 `user:<id>` Webhook；原有 `role:<name>` 与 `*` 订阅仍对每条原始消息只投递一次。`--secret-stdin` / `--secret-file` 在默认 JSON 格式下用于 Standard Webhooks 签名，密钥须为 `whsec_...` 或标准 base64。URL 可写 `{secret}` 占位符，发送前才替换为加密保存的密钥，此时不再计算签名头，密钥可为任意非空值。若接收端使用静态 `Authorization: Bearer ...` 或 `X-Webhook-Secret` 等认证头，请改用 `--header K=V` 传入：

```bash
# Standard Webhooks 签名（whsec_... 或标准 base64）
printf '%s' "$WEBHOOK_SECRET" | hbots ops notify webhook set \
  --to user:<bot_user_id> \
  --url https://example.com/webhook \
  --secret-stdin

# URL 密钥占位符（存储、列表与错误信息只保留 {secret}）
printf '%s' "$BOT_TOKEN" | hbots ops notify webhook set \
  --to user:<bot_user_id> \
  --url 'https://api.example.com/bot{secret}/send' \
  --secret-stdin

# Telegram sendMessage（chat_id、文本；可选 inline keyboard）
printf '%s' "$BOT_TOKEN" | hbots ops notify webhook set \
  --to user:<bot_user_id> \
  --url 'https://api.example.com/bot{secret}/sendMessage' \
  --secret-stdin \
  --format telegram \
  --telegram-chat-id 123456789 \
  --telegram-keyboard '[[{"text":"Open","url":"https://example.com"}]]'

# 静态认证头（如 Authorization: Bearer ... 或 X-Webhook-Secret）
hbots ops notify webhook set \
  --to user:<bot_user_id> \
  --url https://example.com/webhook \
  --header "Authorization=Bearer <token>"

hbots ops notify webhook list
hbots ops notify webhook test <webhook_id>
hbots ops notify webhook delete <webhook_id>
```

支持 `--secret-file <path>`、`--clear-secret`、可重复的 `--header K=V`、`--disabled`、`--format telegram`、`--telegram-chat-id` 与 `--telegram-keyboard`。Telegram 格式优先使用消息 payload 的 `text` 与 `inline_keyboard`，否则回退到 kind/payload 文本和 Webhook 上保存的键盘；没有按钮时发送纯文本。服务端会加密保存密钥与请求头，所有响应与输出均为脱敏视图（仅显示 `has_secret` 与请求头名称，不回显密钥或请求头值）。

## 六、推荐的 Bot 工作流

1. **自检**：`query` → `auth.me`，确认身份与角色为 `bot`。
2. **发现**：`tools/list`，只调用清单里存在的流水线，不要猜测流水线名称。
3. **提交一次**：`cmd` → `github.pr.submit`，记下返回的 `job_name`。
4. **等待回执**：按合理间隔（如 30 秒到数分钟，并设置总超时）调用 `notify.pull`，直到收到该 `(repo, pr_number, head_sha)` 对应的终态回执。若处于审批态，先告知负责的人类「PR 正在等待审批」，不要自行重试或绕过。
5. **按回执行动**：`returned` 则修复后换新 `head_sha` 提交；`merge_rejected` 则确认新提交并重新提交；`approval_rejected` 则停止并把结果回报给人类。

**避免重复提交**：服务端以 `repo`、`pr_number`、`head_sha` 三元组生成轮询任务名（`job_name`）；审批工单也按该三元组关联最新工单。Bot 侧应遵循同样的幂等习惯：同一三元组只提交一次，并在本地记录已提交的 `job_name`；网络超时后先通过 `notify.pull` 确认，而不是立即重发。`head_sha` 变化代表新的交付，属于新的一次提交。

## 七、安全边界

- Bot **不持有管理员凭据**：不要向 Bot 提供 `ops_token`、配对码或审批人 Token。
- Bot **不接触真实上游密钥**：GitHub Token 等密钥只存在于服务端密钥库，由网关在出站请求时注入；Bot 无需也无法读取。
- Bot **只能通过受控流水线执行动作**：能做什么由流水线守卫与角色决定，高风险动作由人类审批；审批界面展示的是网关采集的不可篡改快照，而非 Bot 自拟的摘要。
- Bot 的提示词与日志中不要出现 `<bot_token>`；怀疑泄露时，管理员用 `hbots ops auth user revoke-token <user_id> <token_id>` 吊销并重新签发，必要时用 `hbots ops auth user freeze <user_id>` 冻结账号。
- 示例中的地址与 Token 均为占位符，请以管理员提供的真实值替换，且不要把真实值提交到任何仓库。
