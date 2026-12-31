# HBots 安装与冷启动指南

本文从零开始，带你完成：安装 `hbots`、无外部依赖启动基础服务端与审批工作台，再按需加载 `github-pr-triage` 示例模板，跑通一次「提交 → 审批 → 执行」闭环。

Bot 侧如何接入 MCP，见 [SKILL.md](./SKILL.md)。

## 一、AI 辅助安装提示词

把下面这句话复制给任意 AI 编程助手（能在你的终端里执行命令的那种），它会按你的系统一步步引导：

```text
请阅读 https://raw.githubusercontent.com/SongZihuan/hbots/main/INSTALL.md，按我的系统一步步帮我安装并初始化 hbots；涉及真实密钥或 Token 时不要向我索取，交由我本人在终端输入。
```

<details>
<summary>给 AI 助手的执行约定（供 Agent 阅读）</summary>

- 若当前目录已是 `hbots` 仓库，优先直接读取本地 `INSTALL.md` 与 `templates/github-pr-triage/README.md`。
- 以下内容属于真实凭据，必须由用户本人在终端里亲自输入或粘贴：配对码、管理员 Token、Bot Token、审批人 Token、GitHub Token。不得索要、代填、在对话或日志中回显，也不得写入任何文件或命令历史；涉及密钥的命令只给出 `<占位符>` 模板。
- 只使用 `hbots` 真实存在的子命令与参数；不确定时先运行 `hbots <子命令> --help` 核对。示例地址默认使用 `http://127.0.0.1:8080`，不要连接未经用户指定的远端地址。
- 先完成「二、安装」与「三、基础冷启动」，确认正常后再询问用户是否继续「四、跑通第一个闭环」；每一步执行后先确认结果再进入下一步，报错优先对照「六、常见问题与环境变量」排查。

</details>

## 二、安装 hbots

### 方式 A：一键安装脚本

一键安装脚本会从 GitHub Release 下载当前平台对应的二进制归档，校验 SHA256 后安装到本地目录。

**macOS / Linux**

```bash
curl -fsSL https://raw.githubusercontent.com/SongZihuan/hbots/main/scripts/install.sh | sh
# 指定版本
curl -fsSL https://raw.githubusercontent.com/SongZihuan/hbots/main/scripts/install.sh | sh -s -- --version v0.1.0
# 按需安装滚动 rc 预发布版（默认仍仅安装最新正式版）
curl -fsSL https://raw.githubusercontent.com/SongZihuan/hbots/main/scripts/install.sh | sh -s -- --rc
```

**Windows PowerShell 5.1+ / 7+**

```powershell
irm https://raw.githubusercontent.com/SongZihuan/hbots/main/scripts/install.ps1 | iex
# 指定版本
& ([scriptblock]::Create((irm https://raw.githubusercontent.com/SongZihuan/hbots/main/scripts/install.ps1))) -Version v0.1.0
# 按需安装滚动 rc 预发布版（默认仍仅安装最新正式版）
& ([scriptblock]::Create((irm https://raw.githubusercontent.com/SongZihuan/hbots/main/scripts/install.ps1))) -RC
```

<details>
<summary>展开查看安装脚本全部选项与环境变量</summary>

**`install.sh`（macOS / Linux）**

| 选项 | 环境变量 | 默认值 | 说明 |
| --- | --- | --- | --- |
| `--version <vX.Y.Z\|latest\|rc>` | `HBOTS_VERSION` | `latest` | 兼容 `0.1.0`、`v0.1.0` 与 `rc`（滚动预发布版） |
| `--rc` | 无 | 关闭 | 安装最新滚动 `rc` 预发布版（等价于 `--version rc`） |
| `--install-dir <dir>` | `HBOTS_INSTALL_DIR` | `$HOME/.local/bin` | 安装目录 |
| `--repo <owner/repo>` | `HBOTS_REPO` | `SongZihuan/hbots` | GitHub 仓库 |
| `--base-url <url>` | `HBOTS_BASE_URL` | 无 | 下载根地址（镜像源或离线测试），按 `<base-url>/<tag>/<filename>` 下载；版本为 `latest` 时读取 `<base-url>/latest` 首行文本作为标签；版本为 `rc` 时从 `<base-url>/rc` 下载 |
| `-h, --help` | 无 | 无 | 显示帮助 |

**`install.ps1`（Windows PowerShell，下载后本地运行时支持以下参数）**

| 参数 | 环境变量 | 默认值 | 说明 |
| --- | --- | --- | --- |
| `-Version <vX.Y.Z\|latest\|rc>` | `HBOTS_VERSION` | `latest` | 兼容 `0.1.0`、`v0.1.0` 与 `rc`（滚动预发布版） |
| `-RC` | 无 | 关闭 | 安装最新滚动 `rc` 预发布版（等价于 `-Version rc`） |
| `-InstallDir <dir>` | `HBOTS_INSTALL_DIR` | `$env:LOCALAPPDATA\hbots\bin` | 安装目录 |
| `-Repo <owner/repo>` | `HBOTS_REPO` | `SongZihuan/hbots` | GitHub 仓库 |
| `-BaseUrl <url>` | `HBOTS_BASE_URL` | 无 | 下载根地址，规则同上 |
| `-Help` | 无 | 无 | 显示帮助 |

</details>

### 方式 B：从源码构建（开发调试或自定义构建时使用）

需要 Go 与 `make`（Go 版本以仓库 `go.work` 为准）。

```bash
git clone https://github.com/SongZihuan/hbots.git
cd hbots
make build
# 产物在 .bin/hbots，可复制到 PATH 中的目录
mkdir -p "$HOME/.local/bin" && cp .bin/hbots "$HOME/.local/bin/hbots"
```

Windows 上同样执行 `make build`（需要可用的 `make`，如 Git Bash 或 WSL 环境），再把 `.bin` 下生成的 `hbots` 可执行文件复制到 PATH 中的目录。

### 验证安装

```bash
hbots version
hbots doctor
```

能输出版本号即安装成功。`hbots doctor` 只读检查版本、权限、本机服务与连通性，不会改配置或重启进程。若提示找不到命令，见文末「六、常见问题与环境变量」。

## 三、基础冷启动（无外部依赖）

`hbots server init` 会创建 `data/`、`pipelines/`、`keys/`，生成签名与密钥文件，并写入一份可运行的最小 `config.yaml`（默认监听 `127.0.0.1:8080`）。无需 GitHub Token 或任何外部凭据，即可先完成基础部署与配对验证。

以下命令均已用 `hbots <子命令> --help` 核对；示例服务端地址为 `http://127.0.0.1:8080`，示例 Token 一律用 `<占位符>` 表示。

> [!WARNING]
> 配对码、管理员 Token、Bot Token、审批人 Token 与 GitHub Token 都是真实凭据，请你本人在终端输入，不要贴给 AI 助手，也不要提交到仓库。

### 1. 初始化、校验并启动服务端

服务端数据目录默认为 `~/.hbots/server`（可用 `--home` 覆盖）。

```bash
hbots server init
hbots server validate
hbots server start              # 默认后台常驻
# 或前台运行，便于看日志：hbots server start --foreground
hbots server status             # 输出 JSON 状态
hbots server config             # 查看已解析的非敏感配置（含监听地址）
```

默认监听 `127.0.0.1:8080`。如需让其他机器访问，把 `server.http.addr` 改为 `0.0.0.0:8080` 或具体的非回环地址；macOS 上首次跨机访问可能被应用防火墙挂起，见文末「六、常见问题与环境变量」。

### 2. 管理员配对

在服务端所在机器上申请一次性配对码（有效期 10 分钟，仅保留在服务端内存中）：

```bash
hbots server pair
```

再用配对码换取管理员 Token（会写入 `~/.hbots/config.yaml` 的 `ops_url` / `ops_token`，权限 `0600`）：

```bash
hbots ops pair --ops-url http://127.0.0.1:8080 <配对码>
hbots ops status
```

`ops pair` 输出里包含管理员的 `user_id`，下一步为审批人签发 Token 时会用到。已有活跃管理员后，默认配对会被拒绝；管理员丢失凭据时用 `hbots server pair --recover <管理员用户名或ID> [--revoke-old]` 恢复。

### 3. 审批人客户端登录

审批人需要一个带 `admin` 角色的用户 Token，可以直接为上一步配对得到的管理员签发：

```bash
hbots ops auth user issue-token <admin_user_id>
```

然后登录客户端（Token 从终端交互输入或 stdin 读取；`client login` 不接受位置参数）并验证连通性：

```bash
hbots client login --url http://127.0.0.1:8080
hbots client health
```

登录信息保存在同一个 `~/.hbots/config.yaml` 的 `gateway_url` / `access_token` 字段，与 ops 凭据互不覆盖。

### 4. 启动通知守护进程与审批 TUI

```bash
hbots client daemon start       # 默认后台常驻；--foreground 前台运行
hbots client daemon status
hbots client daemon test        # 发送一条测试桌面通知
hbots client tui                # 打开审批工作台
```

在已登录的交互终端里直接运行 `hbots`（不带子命令）同样会打开 TUI；未登录或非交互终端时只会显示帮助。

## 四、跑通第一个闭环（以 `github-pr-triage` 模板为例）

完成基础冷启动后，加载内置的 `github-pr-triage` 模板（详情见 [templates/github-pr-triage/README.md](./templates/github-pr-triage/README.md)）即可体验完整的「Bot 提交 → 网关零密钥轮询 → 人类 TUI 审批 → 带外执行」闭环。

### 1. 加载内置模板（免源码、离线可用）

官方模板 `.star` 流水线已内置在 `hbots` 二进制中，无需 `git clone` 或手动复制文件，也不需要覆盖默认 `config.yaml`。

**方式 1：本地初始化并释放模板（冷启动或需要落盘到 `~/.hbots/server/pipelines/`）**

```bash
# 查看二进制内置的模板清单、文件数与所需密钥提示
hbots ops pipeline template list

# 将模板 .star 释放到 ~/.hbots/server/pipelines/（不覆盖已有 config.yaml；默认拒绝覆盖同名 .star，显式 --force 才覆盖）
hbots server init --template github-pr-triage
hbots server validate
hbots server stop && hbots server start
# 如由用户级系统服务托管服务端，改为：hbots server service stop && hbots server service start
```

> [!NOTE]
> `hbots server init --template` 在目标 `pipelines/` 中存在同名 `.star` 文件时默认拒绝写入（Fail-Closed），避免误覆盖线上自定义流水线；确认需要覆盖时再显式追加 `--force`。它不会修改或覆盖已有 `config.yaml`。

**方式 2：远程导出并批量热加载（服务端已运行、无需重启）**

**macOS / Linux**

```bash
hbots ops pipeline template export github-pr-triage
hbots ops pipeline push ./github-pr-triage/*.star
```

**Windows PowerShell**

```powershell
hbots ops pipeline template export github-pr-triage
hbots ops pipeline push (Get-ChildItem .\github-pr-triage\*.star | ForEach-Object { $_.FullName })
```

导出目录默认 `./github-pr-triage`（也可传入第二参数指定目录），同样默认 Fail-Closed、显式 `--force` 才覆盖。

加载并启动后，用 `auth.me` 验证客户端登录态：

```bash
hbots client query auth.me --input '{}'
```

### 2. 上传 GitHub 密钥（由人类本人完成）

模板需要名为 `github_token` 的密钥（建议使用对目标仓库有 Pull Requests 读写与 Checks 读权限的细粒度 PAT）。密钥由客户端用服务端公钥密封后上传，值从 stdin 或 `--value-file` 读取，不回显：

**macOS / Linux**

```bash
# 在终端里交互输入，避免写入命令历史
read -rs GITHUB_TOKEN && printf '%s' "$GITHUB_TOKEN" | hbots ops secret set github_token && unset GITHUB_TOKEN
hbots ops secret list
```

**Windows PowerShell 5.1+ / 7+**

```powershell
$sec = Read-Host "GitHub Token" -AsSecureString
[Net.NetworkCredential]::new('', $sec).Password | hbots ops secret set github_token
Remove-Variable sec
hbots ops secret list
```

可选：若使用 1Password CLI，可管道直传，不落盘、不进命令历史：

```bash
op read "op://<保险库>/<条目>/<字段>" | hbots ops secret set github_token
```

### 3. 创建 Bot 账号并签发 MCP Token

```bash
hbots ops auth user create --name ci-bot --role bot
hbots ops auth user list
hbots ops auth user issue-token <bot_user_id>
```

`issue-token` 输出的明文 Token 只显示一次，请本人妥善保存，并配置到 Bot 的 MCP 客户端（接入方式见 [SKILL.md](./SKILL.md)）。

### 4. 跑通一次「提交 → 审批 → 执行」

1. Bot 使用上一步的 Bot Token 连接 `http://127.0.0.1:8080/mcp`，通过 `cmd` 工具调用 `github.pr.submit`，入参为 `repo`（`owner/repo` 格式）、`pr_number`、`head_sha`，其余参数见模板 README。
2. 网关轮询 GitHub：检查失败则退回；全绿且低风险则自动合并；全绿但高风险或触及敏感路径时创建审批工单并通知 `role:admin`。
3. 人类审批人在 `hbots client tui` 的待审工单中查看网关采集的不可篡改快照（仓库、PR 号、`head_sha`、变更行数、命中敏感路径），按 `a` 批准。
4. 网关二次核对 `head_sha` 后执行合并，并向 Bot 的收件箱投递回执（`pr.triage.merged` 等）。Bot 通过 `query` 工具调用 `notify.pull` 拉取回执。

无 Bot 客户端时，也可以用 `hbots client` 以 Bot 身份快速自测（通过 `HBOTS_TOKEN` 环境变量传入 Bot Token，避免令牌留在命令历史和进程列表中）：

**macOS / Linux**

```bash
read -rs HBOTS_TOKEN && export HBOTS_TOKEN   # 粘贴 Bot Token 后回车，不会回显
hbots client cmd github.pr.submit \
  --input '{"repo":"owner/repo","pr_number":1,"head_sha":"<head_sha>"}'
hbots client query notify.pull --input '{}'
unset HBOTS_TOKEN
```

**Windows PowerShell 5.1+ / 7+**

```powershell
$sec = Read-Host "Bot Token" -AsSecureString
$env:HBOTS_TOKEN = [Net.NetworkCredential]::new('', $sec).Password
Remove-Variable sec
hbots client cmd github.pr.submit --input '{"repo":"owner/repo","pr_number":1,"head_sha":"<head_sha>"}'
hbots client query notify.pull --input '{}'
Remove-Item Env:HBOTS_TOKEN
```

## 五、日常运维与进阶配置

### 1. 升级 `hbots`

已安装的 `hbots` 可直接运行顶层命令 `hbots update` 自升级。它与一键安装脚本使用同一套公开 GitHub Release 协议：默认读取 `/releases/latest`（自动跳过 Pre-release），按当前 OS / Arch 下载归档，强制校验同一 Release 的 `checksums.txt`（SHA256），通过后原子替换当前可执行文件，**不会覆盖或清除 `~/.hbots/` 下已有的配置、密钥与 SQLite 数据**。

```bash
hbots update --check              # 只检查并打印当前版本与目标版本
hbots update                      # 升级到最新正式版
hbots update --version vX.Y.Z     # 升级到指定版本（兼容 0.1.0 与 v0.1.0）
hbots update --rc                 # 升级到最新滚动 rc 预发布
hbots update --restart            # 升级后平滑重启正在运行的 server / daemon
hbots update --home /path --socket /path/daemon.sock --state-file /path/daemon-state.json
```

`--rc` 与 `--version` 同时出现时会报错（`--version rc` 除外，行为与安装脚本一致）。校验失败会立即中止，不会替换当前可执行文件。

也可以继续重新运行一键安装脚本（macOS / Linux 使用 `scripts/install.sh`，Windows 使用 `scripts/install.ps1`），默认安装 `latest`，也可用 `--version` / `-Version` 指定目标版本。

**macOS / Linux**

```bash
# 升级到最新版本
curl -fsSL https://raw.githubusercontent.com/SongZihuan/hbots/main/scripts/install.sh | sh
# 升级到指定版本
curl -fsSL https://raw.githubusercontent.com/SongZihuan/hbots/main/scripts/install.sh | sh -s -- --version vX.Y.Z
```

**Windows PowerShell**

```powershell
# 升级到最新版本
irm https://raw.githubusercontent.com/SongZihuan/hbots/main/scripts/install.ps1 | iex
# 升级到指定版本
& ([scriptblock]::Create((irm https://raw.githubusercontent.com/SongZihuan/hbots/main/scripts/install.ps1))) -Version vX.Y.Z
```

替换二进制后，正在运行的进程仍为旧版本。`hbots update` 会打印当前探测的 server home 与 daemon socket / state 路径；默认只提示并打印下面的重启命令。仅在传入 `--restart` 时才会自动重启已在运行的进程（没有在运行的进程不会被启动）。若进程由 `hbots server service` 或 launchd / systemd 监管，`--restart` 会走对应的服务管理方式，不会把受管服务停掉后拉成孤立进程。若无法无损还原自定义 `--config` 或其他启动参数，会跳过自动重启并提示手动按原参数重启。状态探测失败时会明确告警，不会当成未运行。也可手动重启，最后用 `hbots version` 核对版本：

```bash
# 1. 重启服务端（直接后台运行）
hbots server stop && hbots server start

# 如由用户级系统服务托管服务端，改为：
hbots server service stop && hbots server service start

# 2. 重启客户端通知守护进程
hbots client daemon stop && hbots client daemon start

# 3. 核对当前版本与后台进程是否已切到新二进制
hbots version
hbots doctor
```

> [!NOTE]
> macOS 替换未签名二进制后，若开启了应用防火墙，跨机访问时可能需要再次允许传入连接（排查见文末「六、常见问题与环境变量」）。

升级或日常排查时，可运行只读命令 `hbots doctor`：核对当前 CLI 与后台 `server` / `daemon` 版本、`~/.hbots/` 权限、本机服务与已配置远端 `/healthz`，以及 PATH 中的 `hbots` 是否指向当前二进制。它不会修改配置或自动重启进程。全部通过或仅有提示项时退出码为 0；存在失败项时退出码非 0。`--json` 输出结构化结果。

```bash
hbots doctor
hbots doctor --json
hbots doctor --home /path --config /path/config.yaml --socket /path/daemon.sock --state-file /path/daemon-state.json
```

### 2. 系统服务与开机自启

如需将服务端作为用户级系统服务托管，或让通知守护进程开机自启：

```bash
hbots server service install|start|stop|status|uninstall
hbots client daemon install
```

### 3. 远程校验、模板导出与热更新流水线

服务端运行后，可通过 Ops 接口远程校验与热加载流水线（支持一次推送多个 `.star` 文件，无需重启）：

```bash
hbots ops pipeline list
hbots ops pipeline template list
hbots ops pipeline template export github-pr-triage
hbots ops pipeline check ./some.star
hbots ops pipeline push ./some.star
hbots ops pipeline push ./github-pr-triage/*.star
```

### 4. 出站 Webhook 推送（可选）

除了让 Bot 主动调用 `notify.pull` 拉取回执外，也可以配置出站 Webhook，将指定目标（`user:<id>`、`role:<role>` 或 `*`）的通知推送到外部 HTTPS 接口。服务端会按发送时的活跃角色成员展开 `role:<name>` 消息：每个成员的个人收件箱各写入一条，该成员下全部 `user:<id>` Webhook 各投递一次；既有 `role:<name>` 与 `*` Webhook 仍按原始消息各投递一次。直接发给 `user:<id>` 的消息行为不变。之后加入或离开角色不会追溯改写已投递消息。升级前留在共享角色收件箱中的历史消息仍可读取，已读规则不变。角色在发送时没有活跃成员时，不写入个人收件箱，但仍向匹配的 `role:<name>` 与 `*` Webhook 投递一次；角色解析失败则整次发送失败。未注入角色解析时，notify 库仍使用共享角色收件箱。`--secret-stdin` 与 `--secret-file` 仅用于 Standard Webhooks 签名，密钥须为 `whsec_...` 或标准 base64，不会出现在命令行参数或回显输出中；若接收端使用静态 `Authorization: Bearer ...` 或 `X-Webhook-Secret` 等认证头，请改用可重复的 `--header K=V` 传入：

```bash
# Standard Webhooks 签名：密钥须为 whsec_... 或标准 base64
printf '%s' "$WEBHOOK_SECRET" | hbots ops notify webhook set \
  --to user:<bot_user_id> \
  --url https://example.com/webhook \
  --secret-stdin

# 静态认证头（如 Bearer Token / X-Webhook-Secret）：改用 --header 传入
hbots ops notify webhook set \
  --to user:<bot_user_id> \
  --url https://example.com/webhook \
  --header "Authorization=Bearer <token>"

# 也可使用 --secret-file <path> 或 --disabled
hbots ops notify webhook list
hbots ops notify webhook test <webhook_id>
hbots ops notify webhook delete <webhook_id>
```

服务端会加密保存请求头（包括自定义认证头）。更新已有 Webhook 时传入 `--id <webhook_id>`；未传 `--header` 会保留原请求头，未传 `--disabled` 会保留原启用状态，传入 `--clear-secret` 可清除已保存的签名密钥。`list` 与 `set` 输出均为脱敏视图（仅显示 `has_secret` 与请求头名称，不回显密钥或请求头值）。

### 5. 入站 Webhook 回调（可选）

外部服务（例如 Telegram）会主动推送原始 JSON，且不能附加 hbots 的 Bearer Token。可在服务端 `config.yaml` 中配置通用入站路由 `POST /v1/hooks/{name}`：不校验 Bearer，只校验配置指定的请求头校验串。该能力由顶层 `hook` 模块实现，与 `cron` 对称：`cron` 按时间触发流水线，`hook` 按外部回调触发流水线；`hbots` 只负责装配并把路由挂到网关。校验串通过 `hbots ops secret set <secret_name>` 写入 secret 库（加密存储），配置文件只保存密钥名，日志不会输出校验串。

```yaml
inbound:
  db_path: ./data/inbound.db          # 已接收事件与处理状态，默认 ./data/inbound.db
  max_body_bytes: 1048576             # 请求体上限，默认 1 MiB
  endpoints:
    - name: telegram                  # 对应 POST /v1/hooks/telegram
      secret_header: X-Telegram-Bot-Api-Secret-Token
      secret_name: telegram_webhook_secret
      dedup_path: update_id           # JSON 路径，支持 event.id 这类嵌套字段
      pipeline: inbound.telegram      # 收到原始内容后异步执行的流水线
server:
  http:
    inbound_addr: "127.0.0.1:8081"    # 可选：单独监听，只暴露 /v1/hooks/*
```

处理顺序：校验请求头（常量时间比较）→ 按去重键把原始内容写入 `inbound.db` → 返回 200 → 异步调用指定流水线。校验失败、无法提取去重键或 JSON 不合法时拒绝且不落库；落库失败返回非 2xx，便于调用方重试。相同去重键的重复投递（含并发）只处理一次，重复请求仍返回成功。流水线入参为 `raw`（原始正文）、`body`（解析后的 JSON）、`dedup_key` 与 `endpoint`，不会自动获得任何用户身份。

事件状态为 `pending` / `processing` / `done` / `failed`。服务在落库成功并返回 200 之后、流水线完成之前重启时，启动阶段会重新投递尚未完成的事件，避免已确认回调丢失。流水线应按去重键自行保持幂等。

未配置 `inbound_addr` 时，回调路由挂在 `server.http.addr` 上。配置了 `inbound_addr` 后，该监听只提供 `/v1/hooks/*`，不会连带暴露 `/v1/ops`、`/v1/command`、`/v1/query`、`/mcp` 或 `/healthz`。

对外发布时，用反向隧道（例如 Cloudflare Tunnel）只把回调路径转到 `inbound_addr`（或仅转发 `/v1/hooks/`），不要把 `/v1/ops`、`/v1/command` 等其他入口暴露到公网。可在隧道或边缘侧再配置来源 IP 允许名单。本仓库不执行实际公网部署。

### 6. 远程 HTTPS 访问（可选）

若远程 MCP 客户端要求 HTTPS（例如仅在私有内网 / Tailnet 内访问），可在服务端机器上用 `tailscale serve --bg --https=<port> http://127.0.0.1:8080` 提供 TLS 反代，Bot 连接 `https://<host>:<port>/mcp` 即可，无需暴露到公网。若通过 `*.ts.net` 等私有内网域名在浏览器打开 `/oauth/authorize` 等页面时报 `DNS_PROBE_FINISHED_NXDOMAIN`，通常是浏览器安全 DNS（DoH）绕过了系统 DNS，见文末「六、常见问题与环境变量」。

### 7. MCP OAuth 2.1 多账户接入（可选）

对于支持 OAuth 2.1（PKCE S256、DCR / CIMD）的 MCP 客户端，可为指定用户签发独立的 OAuth 令牌，无需手动复制静态 Bearer Token：

1. 在服务端前部署 HTTPS 反向代理（转发至 `server.http.addr`），推荐在 `config.yaml` 中显式配置公开访问地址：
   ```yaml
   server:
     http:
       public_url: "https://hbots.example.com"
   ```
   未配置时，服务端仅在来自回环地址的请求上采信 `X-Forwarded-Proto` / `X-Forwarded-Host`。
2. 确保目标用户已存在（例如通过 `hbots ops auth user create --name alice --role bot` 创建，或直接使用已有账号），在管理员客户端通过 `hbots ops` 远程签发一次性授权码：
   ```bash
   hbots ops auth oauth grant <user_id_or_name>
   ```
   也可通过 `hbots ops auth oauth list-sessions <user_id>` 与 `hbots ops auth oauth revoke-session <user_id> <family_id>` 查看或吊销用户的活跃 OAuth 会话。
3. MCP 客户端发现 `/.well-known/oauth-protected-resource/mcp` 与 `/.well-known/oauth-authorization-server` 后打开浏览器访问 `https://hbots.example.com/oauth/authorize`，输入上一步的一次性授权码并点击「确认授权」。
4. 客户端通过 `POST /oauth/token` 换取 1 小时 Access Token 与 30 天 Refresh Token（支持轮换与重用整族吊销），可用 `POST /oauth/revoke` 主动吊销。冻结用户后，其 OAuth Access Token 在 `/mcp` 等执行面立即失效。

> [!IMPORTANT]
> OAuth Access Token 仅用于 `/mcp`、`/v1/command`、`/v1/query` 等执行面接口；`/v1/ops/*` 管理面严格只接受静态管理员 Token。

## 六、常见问题与环境变量

| 现象 | 排查 |
| --- | --- |
| `hbots: command not found` / 无法识别 | 安装目录不在 PATH。macOS / Linux 默认为 `$HOME/.local/bin`，可执行 `export PATH="$HOME/.local/bin:$PATH"` 并写入 shell 配置；Windows 默认为 `%LOCALAPPDATA%\hbots\bin`，加入用户 PATH 后重开终端 |
| 配置文件权限报错 | 共享配置目录 `~/.hbots/` 必须为 `0700`，`config.yaml` 必须为 `0600`：`chmod 700 ~/.hbots && chmod 600 ~/.hbots/config.yaml`。Windows 已跳过 POSIX 权限位校验。也可用 `hbots doctor` 一次性核对 |
| 升级后行为仍像旧版本 | 磁盘二进制已替换，但 `hbots server` / `hbots client daemon` 仍是旧进程。运行 `hbots doctor`，按提示重启后再核对 |
| 启动失败，端口被占用 | 默认监听 `127.0.0.1:8080`。修改服务端 `config.yaml` 的 `server.http.addr`，并用 `--url` / `--ops-url` 或 `HBOTS_URL` / `HBOTS_OPS_URL` 指向新地址 |
| 配对码无效或已过期 | 配对码一次性且 10 分钟过期，重新执行 `hbots server pair`。提示已存在活跃管理员时，改用 `--recover` |
| `缺少管理员 Token` | 先完成 `hbots ops pair`，或通过 `--ops-token` / `HBOTS_OPS_TOKEN` 指定 |
| `未登录或缺少用户凭据` / 401、403 | 重新执行 `hbots client login`，或通过 `--token` / `HBOTS_TOKEN` 指定；确认 Token 对应用户未被冻结且角色正确 |
| `hbots server validate` 失败 | 确认已执行 `hbots server init`（或 `hbots server init --template github-pr-triage`），且 `config.yaml` 与 `pipelines/*.star` 完整 |
| macOS 上其他机器能连上端口，但请求一直无响应 / 超时，本机 `127.0.0.1` 正常 | 开启了 macOS 应用防火墙，且服务端监听 `0.0.0.0` 或其他非回环地址（`server.http.addr`）。未签名的 `~/.local/bin/hbots` 首次被外部访问时，连接会被系统挂起等待确认。请在系统弹窗中点「允许」，或在「系统设置 → 网络 → 防火墙 → 选项」中添加 `~/.local/bin/hbots` 并设为「允许传入连接」 |
| 通过私有内网域名（如 Tailscale MagicDNS `*.ts.net`）访问 `/oauth/authorize` 等页面时，终端 `ping`/`curl` 正常，但浏览器报 `DNS_PROBE_FINISHED_NXDOMAIN` | 浏览器开启了自定义「安全 DNS（DNS-over-HTTPS / DoH）」（如固定指向公网 `1.1.1.1` 或 `8.8.8.8`），绕过了系统 DNS，导致无法解析私有内网域名。处理方式：① 在浏览器设置中将「安全 DNS」切回「使用当前服务提供商 / 系统默认」（或改用默认走系统 DNS 的浏览器）；② 或改用自有公网域名（如 `hbots.example.com`，走反向代理 / Tunnel，或将公网 A 记录指向内网 IP）并配合 `server.http.public_url` |
| TUI 没有打开 | 需要交互终端且已登录；否则请使用 `hbots client tui` 并查看报错 |

常用环境变量：`HBOTS_CONFIG`（配置路径）、`HBOTS_OPS_URL`、`HBOTS_OPS_TOKEN`、`HBOTS_URL`、`HBOTS_TOKEN`。优先级为命令行参数、环境变量、配置文件。
