# HBots

**面向人与 AI 协同的命令行与审批工作台。**

HBots 是仓库对外唯一二进制（`hbots`），作为装配层把平级业务子系统接入嵌入式库 [BotGate](../botgate/README.md)，对外提供 6 个顶层命令：

- `hbots server`：管理装配层服务端生命周期、一次性配对码与系统服务托管（`init` / `start` / `pair` / `service`）
- `hbots ops`：通过 Ops HTTP 接口远程配对管理员并管理用户、密钥与流水线
- `hbots client`：普通用户执行面客户端命令行（登录、健康检查、查询/命令调用与后台通知守护进程）
- `hbots version`：查看 `hbots` 版本
- `hbots update`：从 GitHub Releases 检查并升级当前二进制（`--check` / `--version` / `--rc` / `--restart`）
- `hbots doctor`：只读诊断版本一致性、配置权限、本机服务与 `/healthz` 连通性（`--json` / `--home` / `--config` / `--ops-config` / `--socket` / `--state-file`）

## 客户端与管理员独立配置（`~/.hbots/`）

普通用户客户端配置与管理员运维配置分文件存放，且均与服务端数据目录（默认 `~/.hbots/server`）严格隔离：

- 目录权限强制 `0700`，配置文件权限强制 `0600`
- 管理员运维配置默认写入 `~/.hbots/ops.yaml`（`ops_url` / `ops_token`），可通过 `--config` 或环境变量 `HBOTS_OPS_CONFIG` 覆盖
- 普通用户客户端配置默认写入 `~/.hbots/client.yaml`（`gateway_url` / `access_token`），可通过 `--config` 或环境变量 `HBOTS_CONFIG` 覆盖

## 服务端管理（`hbots server`）

```bash
# 服务端默认数据目录 ~/.hbots/server，可用 --home 覆盖
hbots server init
hbots server init --template github-pr-triage   # 释放内置官方模板 .star（默认不覆盖同名文件，--force 才覆盖）
hbots server start                              # 前台启动服务端
hbots server pair                               # 向运行中的服务端申请一次性管理员配对码
hbots server service install                    # 注册用户级系统服务（后台常驻）
hbots server service start                      # 启动/停止/重启/查看状态：start/stop/restart/status
```

Webhook 回调（`POST /v1/hooks/{name}`）由顶层 `hook` 模块处理，与 `cron` 对称；服务端 `config.yaml` 的 `hook` 段只做透传，校验串存 secret 库。可选 `server.http.hook_addr` 单独监听且只暴露回调路径。部署时通过反向隧道仅转发该回调路径，说明见 [INSTALL.md](../INSTALL.md)。

- `hbots server pair` 向运行中的服务端申请一次性管理员配对码（支持 `--recover` 与 `--revoke-old`）。

## 远程运维管理（`hbots ops`）

```bash
# 提交一次性配对码，将管理员凭据写入 ~/.hbots/ops.yaml（0600）
hbots ops pair --ops-url http://127.0.0.1:8080 <pairing_code>
hbots ops status

# 远程用户与 Token 管理
hbots ops auth user create --name bot --role bot
hbots ops auth user list
hbots ops auth user issue-token <user_id>
hbots ops auth user list-tokens <user_id>
hbots ops auth user revoke-token <user_id> <token_id>

# 远程密钥管理（客户端公钥密封上传，输出不含明文）
printf '%s' "$API_TOKEN" | hbots ops secret set api_token
hbots ops secret list
hbots ops secret delete api_token

# 内置官方模板查看与离线导出（无需先配对或连接服务端）
hbots ops pipeline template list
hbots ops pipeline template export github-pr-triage [dir] [--force]

# 远程流水线管理（含校验、批量推送与热加载）
hbots ops pipeline list
hbots ops pipeline check ./demo.star
hbots ops pipeline push ./demo.star
hbots ops pipeline push ./github-pr-triage/*.star
hbots ops pipeline get demo
hbots ops pipeline delete demo
```

## 普通用户客户端（`hbots client`）

```bash
# 登录/登出（支持 --url / --token / stdin 与 --json 结构化输出）
printf '%s' "$USER_TOKEN" | hbots client login --url http://127.0.0.1:8080
hbots client health
hbots client query auth.me --input '{}'
hbots client cmd notify.send --input '{"to":"ops","text":"hello"}'
hbots client logout

# 后台通知守护进程
hbots client daemon start
hbots client daemon status
hbots client daemon test
hbots client daemon stop
hbots client daemon install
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
