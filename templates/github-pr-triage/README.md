# GitHub PR 自动分流标杆模板（`github-pr-triage`）

本模板演示 HBots 的核心协作范式：**Bot 提交 PR 交付请求，网关零密钥轮询 GitHub Checks 与审查反馈，按风险策略自动退回、自动合并或转人工审批，并在审批后二次核对 `head_sha` 防漂移合并。**

模板不包含任何硬编码仓库名、用户名或密钥，所有目标参数与风险阈值均由调用入参或服务端配置传入。

## 模板结构

```text
templates/github-pr-triage/
├── config.yaml                          # 完整配置参考样例（通常无需复制覆盖服务端配置）
├── README.md                            # 本说明文档
└── pipelines/
    ├── auth.me.star                     # 身份查询（MCP / Client 必需）
    ├── pipeline.list.star               # 流水线清单查询（MCP 发现必需）
    ├── notify.pull.star                 # 通知收件箱拉取（Bot 回执与人类 TUI 收件箱）
    ├── ticket.list.star                 # 待审工单列表（仅 admin）
    ├── ticket.get.star                  # 工单详情与不可篡改快照（仅 admin）
    ├── ticket.approve.star              # 批准工单并触发 ticket.approved / ticket.decided 唤醒事件（仅 admin）
    ├── ticket.reject.star               # 驳回工单并触发 ticket.rejected / ticket.decided 立即唤醒流水线（仅 admin）
    ├── github.pr.submit.star            # 入口流水线：接收 PR 交付并登记 cron 轮询
    ├── github.pr.poll.star              # 轮询流水线：分页检查 Checks/GraphQL 审查讨论并按风险分流（仅 cron/admin）
    └── github.pr.approval_merge.star    # 持久化审批流水线：建单 -> 等 ticket.decided -> 批准则二次校验 SHA 合并、驳回则立即结束回执
```

## 三条自动分流路径

1. **Checks 失败或存在未解决审查讨论**：通过 GitHub GraphQL `reviewThreads` 与分页 Reviews/Check-Runs 收集全部失败项与未解决讨论（含 `CHANGES_REQUESTED` 审查意见），向提交方投递 `pr.triage.returned` 回执成功后再注销轮询任务。
2. **全绿 + 低风险小改动**（总变更行数 `<= max_auto_merge_lines` 且未命中 `sensitive_paths`）：携带 `head_sha` 乐观锁直接调用 GitHub Merge API，投递 `pr.triage.merged`（`auto_merged: true`）回执后再注销轮询任务。
3. **全绿 + 高风险大改动或触及敏感路径**：进入异步持久化流水线 `github.pr.approval_merge`（触发成功后再注销轮询任务），创建带结构化快照的 `ticket` 并通知 `role:admin`。审批消息 `pr.triage.approval_required` 携带通用 `actions`：「通过」调用 `ticket.approve`，「拒绝」调用 `ticket.reject`，参数均为对应工单号。人类管理员在 TUI/客户端审批后触发 `ticket.decided`：
   - 若驳回（`decision: "rejected"`）：立即唤醒流水线，向提交方投递 `pr.triage.approval_rejected` 并正常结束（不等待超时）；
   - 若批准（`decision: "approved"`）且 `head_sha` 未变化：执行 Merge 并向提交方投递 `pr.triage.merged`（`auto_merged: false`）；
   - 若批准后 `head_sha` 已变化：拒绝合并并向提交方及审批角色投递 `pr.triage.merge_rejected`（`reason: "head_sha_changed"`）；
   - **最新工单权威与重试幂等**：同一 `(repo, pr_number, head_sha)` 下 `github.pr.poll` 仅以最新一张工单作为唯一权威状态（`pending` 不重复建单、`approved` 直接执行幂等合并、`rejected` 等终态允许发起新一轮审批且不被历史旧工单阻塞）；任何被更新工单取代的旧 `github.pr.approval_merge` 实例均直接以 `superseded` 退出，不触发合并也不发送过期回执。

## 所需密钥与配置

- **密钥名称**：`github_token`（位于 `secret` 命名空间，由 `httpclient` 通过不透明密钥句柄在出站请求时解析并注入）。
- **权限建议**：具备目标仓库 Pull Requests（Read & Write）与 Checks（Read）权限的细粒度 GitHub PAT 或 App Token。
- **自托管 GitHub Enterprise Server**：无需在 `config.yaml` 中配置 `httpclient.secrets` 或任何域名/路径白名单；直接传入 `api_base_url: "https://<ghe-host>/api/v3"` 即可（`github.pr.poll` 会自动将 `/api/v3` 映射为 `/api/graphql`，也支持通过 `graphql_url` 显式覆盖 GraphQL 端点）。

## `github.pr.submit` 入参说明

| 参数 | 必填 | 默认值 | 说明 |
| --- | --- | --- | --- |
| `repo` | 是 | - | 目标仓库，格式 `owner/name` |
| `pr_number` | 是 | - | Pull Request 编号（正整数） |
| `head_sha` | 是 | - | 待检查并锁定的 Head Commit SHA |
| `api_base_url` | 否 | `https://api.github.com` | GitHub API Base URL（必须为 `https://`；Enterprise 可传 `https://<host>/api/v3`） |
| `graphql_url` | 否 | 自动推导 | 可选 GitHub GraphQL URL（必须为 `https://`；未传入时 `/api/v3` 自动映射为 `/api/graphql`，其余拼接 `/graphql`） |
| `max_auto_merge_lines` | 否 | `200` | 低风险自动合并的最大变更行数阈值 |
| `sensitive_paths` | 否 | `[".github/", "auth/", "secret/", "security/", "infra/"]` | 敏感路径前缀列表，命中即强制人工审批 |
| `poll_interval` | 否 | `30s` | `cron` 轮询间隔 |
| `merge_method` | 否 | `squash` | 合并方式：`squash` / `merge` / `rebase` |
| `approval_timeout` | 否 | `24h` | 高风险工单等待人工审批的超时时间 |
| `approver_role` | 否 | `admin` | 审批工单目标角色 |
| `notify_to` | 否 | `user:<提交者ID>` | 回执通知目标信箱 |

## 三端操作步骤

### 1. 服务端初始化与校验

官方模板的 `.star` 流水线已内置于 `hbots` 二进制中，无需克隆源码；`config.yaml` 仅作为完整字段参考，默认配置已可直接运行，不需要覆盖服务端 `config.yaml`。

```bash
# 一步初始化服务端目录并释放内置模板 .star 到 ~/.hbots/server/pipelines/
# 默认拒绝覆盖同名 .star（Fail-Closed）；如需覆盖请显式传入 --force
hbots server init --home ~/.hbots/server --template github-pr-triage

# 离线静态校验配置、密钥文件与全部 Starlark 流水线
hbots server validate --home ~/.hbots/server

# 启动服务端并生成一次性管理员配对码
hbots server start --home ~/.hbots/server
hbots server pair --home ~/.hbots/server
```

### 2. 运维端配对、注入密钥与分发 Bot 凭据

```bash
# 管理员远程配对
hbots ops pair --ops-url http://127.0.0.1:8080 <pairing_code>

# 公钥密封上传 GitHub Token（明文不落盘、不回显）
printf '%s' "$GITHUB_TOKEN" | hbots ops secret set github_token

# （可选）免重启导出内置模板并通过 Ops 接口批量热推送/更新
hbots ops pipeline template export github-pr-triage
hbots ops pipeline push ./github-pr-triage/*.star

# 创建 Bot 账号并签发 Token
hbots ops auth user create --name ci-bot --role bot
hbots ops auth user issue-token <bot_user_id>
```

### 3. Bot 端（MCP）与人类审批端（TUI / Client）协同

- **Bot 端**：使用 Bot Bearer Token 连接服务端 `/mcp`（Streamable HTTP），通过 `tools/call` 调用 `cmd` 执行 `github.pr.submit` 提交 PR，随后可通过 `query` 调用 `notify.pull` 拉取分流回执（`pr.triage.returned` / `pr.triage.merged` / `pr.triage.merged_different_sha` / `pr.triage.merge_rejected` / `pr.triage.approval_rejected`；其中轮询发现同 `head_sha` 已被合并时返回 `pr.triage.merged`，且固定标记 `auto_merged: false` 与 `already_merged: true`）。MCP 工具列表只按类型列出流水线，不按角色过滤；Bot 直接调用内部轮询或审批工单接口时会被对应流水线的 `guard` 拒绝。
- **人类端**：登录管理员凭据后运行 `hbots client tui`，在待审工单列表中查看网关采集的不可篡改快照（仓库、PR 号、`head_sha`、变更行数、命中敏感路径），按 `a` 确认批准后触发 `ticket.approved`，网关自动二次核对 `head_sha` 并完成合并。
