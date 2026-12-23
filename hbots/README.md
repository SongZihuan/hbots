# HBots

**面向人类的协作入口（CLI + TUI）。**

HBots 承接人类侧交互：本地初始化、通知收件与审批入口。它通过 BotGate 的标准 HTTP API 与网关通信，不接管 Bot 的大脑与推理运行时。

当前提供 `hbots init`、`hbots serve`、`hbots server`、`hbots user`、`hbots secret`、`hbots pipeline`、`hbots validate`、`hbots client`、`hbots token`、`hbots tui`、`hbots demo` 与交互式 TUI。仓库对外唯一二进制是 `hbots`。[BotGate](../botgate/README.md) 作为嵌入式库被本模块装配，不提供独立用户 CLI。

## 人类客户端配置（`~/.hbots/`）

人类端配置与 BotGate 服务端工作区严格隔离，默认写在 `~/.hbots/config.yaml`：

- 目录权限强制 `0700`，配置文件权限强制 `0600`
- 仅保存 `gateway_url`（默认 `http://127.0.0.1:8080`）、审批人 `access_token`，以及可选的 `profile` / `subject`
- **绝不写入** `GITHUB_TOKEN`、`NOTIFY_SIGNING_SECRET`、`GITHUB_WEBHOOK_SECRET` 等服务端带外执行密钥

可用 `--config` 或环境变量 `HBOTS_CONFIG` 覆盖配置路径，便于测试隔离。

## 新仓一步初始化

```bash
go run ./cmd/hbots init --repo owner/name --workspace ./.botgate --url http://127.0.0.1:8080
```

`hbots init` 会串联完成：

1. 复用 BotGate 公开工作区模板，生成 `./.botgate`（可用 `--workspace` 覆盖）；当 `--url` 指向本地地址且带显式端口时，同步写入工作区 `server.http.addr`
2. 把 `pipelines/githubflow.*.star` 与 `pipelines/github.release.star` 中的 `owner` / `name` 钉死为指定仓库，并接通本地 `notify` 出口（`adapter: local`，通知写入本地收件箱，可用 `notify.pull` 拉取）
3. 签发 Bot 身份（`subject=bot`, `scope=bot`）与审批人身份（`subject=human-approver`, `scope=ops-approver`）
4. 把网关地址与审批人 Token 写入 `~/.hbots/config.yaml`（`0600`）
5. 在终端打印 Bot Token（仅一次），并提示在服务端导出 `GITHUB_TOKEN` 后运行 `hbots serve`

未传 `--repo` 时，交互终端会提示输入 `owner/name`。初始化后的工作区可通过 `hbots validate`。明文 Token 只在 `hbots init` 与 `hbots token issue` 当时打印，不经过 `auth.issue` 流水线。

## 对称 Token 管理

```bash
hbots token issue  -c ./.botgate --subject ops --scope human
hbots token list   -c ./.botgate
hbots token revoke -c ./.botgate --id <token_id>
hbots token delete -c ./.botgate --id <token_id>

# 也可直接指向 auth 数据库、其所在目录，或 tokens.json
hbots token list --store ./.botgate/data/auth.db
```

`issue` / `list` / `revoke` / `delete` 直接读写工作区 auth 数据库旁边的 `tokens.json`（只存哈希）。`--store` 指定该数据库文件、其所在目录或 `tokens.json`；省略时用 `-c`，或在当前目录的 `config.yaml` / `./.botgate/config.yaml` 中解析 `plugins.auth.config.db_path`。`list` 只打印 id、subject、scope 与吊销状态。流水线侧保留无明文的 `auth.me`（以及既有的 `auth.update`）；不提供会回执明文的签发流水线。

## 网关进程、静态校验与 HTTP 客户端

配置文件读取、环境变量覆盖、默认值合并与总装配都在 HBots 完成。BotGate 只接收已经填好的纯 Go `Config`。

```bash
# 离线校验配置与流水线（失败时非 0 退出）
hbots validate -c ./.botgate

# 启动核心 HTTP 服务与插件宿主；SIGINT/SIGTERM 触发优雅关闭
export GITHUB_TOKEN=...
hbots serve -c ./.botgate --validate

# 生产 HTTP 客户端（面向运维脚本与 Agent；stdout 为 JSON）
export BOTGATE_URL=http://127.0.0.1:8080
export BOTGATE_TOKEN=<token>
hbots client health
hbots client query pipeline.list
hbots client query auth.me --input '{}'
hbots client command notify.send --input '{"to":"ops","text":"hello"}'
```

`hbots client` 只读取 `--url` / `--token` / `--timeout` 与环境变量 `BOTGATE_URL` / `BOTGATE_TOKEN`，不读取 `~/.hbots/` 等人类端配置。`query` 与 `command` 必须提供非空 Token；缺失 Token、非 2xx 响应或非法 JSON 输入都会非 0 退出。错误信息不会回显 Token 明文。

生产工作区模板位于 `internal/server/workspace/templates/`。

## 控制面单二进制命令

装配层工作区使用 `kernel` / `auth` / `secret` 配置与密钥文件。控制面命令直接调用配置加载与子系统 `Service`，不进入 BotGate 流水线。既有 `hbots serve` 与 `hbots token` 保持兼容。

```bash
# 服务端默认数据目录 ~/.hbots/server，可用 --home 覆盖
hbots server init
hbots server start
hbots server status
hbots server stop
hbots server validate
hbots server config
hbots server service install
hbots server start --foreground --home ./site -c ./site

# 首次配对 admin、创建用户并签发 Token（明文只显示一次）
hbots user pair-admin -c ./site --name admin
hbots user create -c ./site --name bot --role bot
hbots user list -c ./site
hbots user issue-token -c ./site --id <user_id>
hbots user revoke-token -c ./site --id <token_id>

# 密钥值只从 stdin 或 --value-file 读取，命令输出不含明文
printf '%s' "$API_TOKEN" | hbots secret set -c ./site --name api_token
hbots secret list -c ./site
hbots secret delete -c ./site --name api_token

hbots pipeline list -c ./site
hbots pipeline check -c ./site
hbots validate -c ./site
```

`hbots validate` 对旧版 `engine`/`plugins` 工作区继续做原有静态检查；对装配层配置则校验配置文件、密钥、工作区与 Starlark 流水线语法/加载，不启动监听端口。

## 审批工作台 TUI

```bash
go run ./cmd/hbots tui
go run ./cmd/hbots tui --config ~/.hbots/config.yaml --gateway-url http://127.0.0.1:8080
```

`hbots tui` 读取人类客户端配置中的 `gateway_url` 与审批人 `access_token`，只通过 BotGate 标准 HTTP API（`/v1/query`、`/v1/command`、`/healthz`）拉取 `notify.pull` 收件箱，并用 `githubflow.get` 刷新工单状态。工作台同时展示待审工单列表与当前选中工单详情，详情包含网关侧防欺骗字段：链接、锁定快照 `head_sha`、`+additions/-deletions · changed_files files`、CI 检查摘要、合并方式，以及申请人/审批人等元数据。按 `a` 后需回车或 `y` 二次确认才会发送 `githubflow.approve`；按 `r` 输入驳回原因后回车确认并发送 `githubflow.reject`。无需手抄 `flow_id` 或 `head_sha`。非交互终端仍按 #48 / PR #50 返回明确报错。`hbots demo` 的旧 TUI 逻辑保持不变。

## Demo 命令

```bash
go run ./cmd/hbots --help
go run ./cmd/hbots version
go run ./cmd/hbots demo --help
```

在交互终端直接运行 `hbots demo` 会启动原有 Bubble Tea TUI；非 TTY 下打印 `demo` 帮助。无头用法与迁入前一致：

```bash
go run ./cmd/hbots demo server init
go run ./cmd/hbots demo server run
go run ./cmd/hbots demo client me --as bot
```

## 开发

在仓库根目录使用 Go workspace（`go.work` 已包含 `./hbots`），可直接运行顶层 `Makefile`：

```bash
make check
# 或按需执行：make build / make test / make lint
```

也可以进入 `hbots/` 单独执行：

```bash
cd hbots
go test ./...
go build ./...
golangci-lint run
```

`tests/pr_release_e2e_test.go` 覆盖跨模块 PR 放行闭环：本地 Mock GitHub、真实 `hbots init`、真实 `hbots serve` HTTP，以及人类侧 `PullInbox` / `Approve` / `Reject`。路径包括静默合并、检查失败、人工驳回、批准时 SHA 漂移与合并冲突。
