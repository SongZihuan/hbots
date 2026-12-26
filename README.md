# HBots

**不接管 Bot 的大脑与推理，只做 AI Bot 与人类平权协作的零密钥带外动作网关与确定性工作流中枢。**

不是让 Bot 每次都亲自执行机械步骤（贵、慢，还容易越权或被 Prompt Injection 劫持），而是把机械化工作固化为极简的 Starlark 流水线：**Bot 写一次流水线、人类审一次权限与审批边界，之后每次执行都零密钥、0-Token、可审批、可审计地永久复用。**

[设计理念与演进愿景](./VISION.md) · [架构设计](./ARCHITECTURE.md) · [核心术语](./GLOSSARY.md)

```mermaid
flowchart LR
    subgraph Actors["组织参与者"]
        Bot["AI Bot（MCP / REST）"]
        Human["人类（CLI / TUI / 现有工具）"]
    end

    subgraph Gate["HBots（确定性编排与隔离边界）"]
        Core["确定性流水线内核"]
        Plugins["可插拔能力层（内置起步套件 / 自定义连接器 / 企业既有系统）"]
    end

    World["外部服务、API 与私有基础设施"]

    Bot <-->|"提交意图 / 接收唤醒"| Core
    Human <-->|"审定边界 / 协作介入"| Core
    Core <-->|"通过统一契约按需编排"| Plugins
    Plugins <-->|"带外安全边界执行"| World
```

## 和直接调工具 / 裸接 MCP 有什么不同

| 维度 | 直接给 Bot 接工具 / 裸接 MCP | 通过 HBots |
| --- | --- | --- |
| **密钥与凭据安全** | Key 暴露在 Bot 运行环境或配置中，易因误操作或注入泄露 | **物理级零密钥带外执行**：明文永不进入 Bot 上下文，仅在网关执行时按需解包 |
| **高风险操作与防注入** | 无状态单次调用，难以卡点；审批摘要易被提示词注入伪造 | **持久化挂起与防篡改审批**：支持跨天等待，TUI 展示网关侧不可篡改的结构化快照 |
| **多步机械流程成本** | Bot 反复轮询、过滤与搬运，持续消耗 Token 且不稳定 | **0-Token 确定性编排**：轮询与规则下沉为 Starlark 哨兵，仅需决策时异步唤醒 Bot |
| **多 Bot 协作与治理** | 多厂商 Bot 重复对接各个服务，难以统一管控 | **组织级统一边界**：多厂商 Bot 与人类共享一套身份、配额、权限与审计 |

「机械化 vs 非机械化工作」的划分与完整设计思考见 [VISION.md](./VISION.md)。

## HBots 能用来做什么？（典型场景）

| 场景 | HBots 怎么解决 | 当前状态 |
| --- | --- | --- |
| **PR 自动分流与高风险审批合并** | Checks 失败退回、低风险自动合并、大改动或敏感路径转人类 TUI 审批并二次核对 `head_sha` 防漂移合并 | `内置开箱模板`（[github-pr-triage](./templates/github-pr-triage/README.md)） |
| **带审批卡点的服务部署与运维动作** | Bot 只提交部署申请，人类核对网关侧不可篡改结构化参数批准后，带外注入密钥调用部署 API / Webhook | `现可编排`（`secret` + `httpclient` + `ticket`） |
| **观察期等待、定时巡检与异步唤醒** | 发布后观察或等待外部回复，由确定性流水线定时轮询，仅在状态变化时唤醒 Bot | `已内置 cron 与持久化挂起`；日历服务 `BotCalendar` 规划中 |
| **融入现有消息渠道（飞书 / 钉钉 / Slack）** | 将待审工单与执行回执推到团队现有群聊 / Webhook，不绑死专属 App | `已支持出站 Webhook`；专属连接器 `BotNotify` 规划中 |
| **受控访问私有资源（NAS / 本地文件）** | Bot 通过受控流水线读取资源名录与文件，无需开放 SSH 或宿主机执行权限 | `规划中`（`BotDrive`） |
| **按配额申请独立执行环境（Docker）** | Bot 按配额申请与释放隔离容器，超额走审批，无需直接暴露宿主机 Docker 权限 | `规划中`（`BotDevs`） |

每个场景的个人开发者视角与企业级演进拆解见 [VISION.md](./VISION.md)。

## 快速开始（5 分钟跑通第一个闭环）

下面以内置的 **`github-pr-triage` 标杆模板** 作为第一课，带你用 5 分钟走通「Bot 提交 → 网关零密钥轮询 → 人类 TUI 审批 → 带外执行」闭环；跑通后你可以用同样的 Starlark 方式编排任意自己的流水线。

> [!TIP]
> **不想手动敲命令？** 直接把下面这句话复制给你的 AI 编程助手（如 Claude Code、Codex、Cursor 等），它会读取 [INSTALL.md](./INSTALL.md) 一步步带你装好：
>
> ```text
> 请阅读 https://raw.githubusercontent.com/SongZihuan/hbots/main/INSTALL.md，按我的系统一步步帮我安装并初始化 hbots；涉及真实密钥或 Token 时不要向我索取，交由我本人在终端输入。
> ```

### 1. 安装 `hbots`

**macOS / Linux**

```bash
curl -fsSL https://raw.githubusercontent.com/SongZihuan/hbots/main/scripts/install.sh | sh
```

**Windows PowerShell**

```powershell
irm https://raw.githubusercontent.com/SongZihuan/hbots/main/scripts/install.ps1 | iex
```

验证安装：

```bash
hbots version
```

源码构建、指定版本与升级说明见 [INSTALL.md](./INSTALL.md)。

### 2. 初始化服务端并加载示例模板

官方模板 `.star` 流水线已内置在 `hbots` 二进制中，无需 `git clone`，直接一步初始化并启动：

```bash
hbots server init --template github-pr-triage
hbots server validate
hbots server start
```

默认拒绝覆盖已有同名 `.star` 文件（显式 `--force` 才覆盖），且不会修改已有 `config.yaml`。如果服务端已在运行，也可免重启离线导出并批量热推送：

```bash
hbots ops pipeline template list
hbots ops pipeline template export github-pr-triage
hbots ops pipeline push ./github-pr-triage/*.star
```

如果只需要先启动无外部依赖的空白服务端，去掉 `--template github-pr-triage` 直接运行 `hbots server init && hbots server validate && hbots server start`（Windows 命令与分步说明见 [INSTALL.md](./INSTALL.md)）。

### 3. 管理员配对、托管密钥与创建账号

```bash
# 申请一次性配对码并完成管理员配对（输出包含管理员 user_id）
hbots server pair
hbots ops pair --ops-url http://127.0.0.1:8080 <配对码>

# 公钥密封上传 GitHub Token（明文不落盘、不回显、不进命令历史）
read -rs GITHUB_TOKEN && printf '%s' "$GITHUB_TOKEN" | hbots ops secret set github_token && unset GITHUB_TOKEN

# 创建 Bot 账号并签发一次性 Bot Token
hbots ops auth user create --name ci-bot --role bot
hbots ops auth user issue-token <bot_user_id>
```

审批人登录并打开 TUI 审批工作台：

```bash
hbots ops auth user issue-token <admin_user_id>
hbots client login --url http://127.0.0.1:8080
hbots client daemon start && hbots client tui
```

### 4. 接入 AI Bot（MCP）

在支持 Streamable HTTP 的 MCP 客户端中添加以下配置：

```json
{
  "url": "http://127.0.0.1:8080/mcp",
  "headers": {
    "Authorization": "Bearer <bot_token>"
  }
}
```

服务端仅暴露 `query` 与 `cmd` 两个通用工具，Bot 按流水线类型调用即可。完整协议说明见 [SKILL.md](./SKILL.md)；暂无 Bot 客户端时，也可用 `hbots client cmd` 自测（见 [INSTALL.md](./INSTALL.md)）。

## 文档导航

| 我想…… | 看这份文档 |
| --- | --- |
| 从零安装、冷启动、升级与排查常见问题 | [INSTALL.md](./INSTALL.md) |
| 把支持 MCP 的 AI Bot / 编码 Agent 接入 `hbots` | [SKILL.md](./SKILL.md) |
| 了解内置 PR 审批模板与入参 / 流水线结构 | [templates/github-pr-triage/README.md](./templates/github-pr-triage/README.md) |
| 了解 CLI / TUI 命令与 `~/.hbots/` 共享配置 | [hbots/README.md](./hbots/README.md) |
| 在 Go 项目中嵌入 `botgate` 编排微内核 | [botgate/README.md](./botgate/README.md) |
| 了解模块分层、目录拓扑与依赖边界守卫 | [ARCHITECTURE.md](./ARCHITECTURE.md) |
| 查阅项目核心术语定义 | [GLOSSARY.md](./GLOSSARY.md) |
| 了解设计理念、典型场景与企业演进路线 | [VISION.md](./VISION.md) |

## 仓库结构与路线图

### 当前已实现模块（`go.work` 纳管的 10 个独立 Go 模块）

- **核心层**
  - [hbots/](./hbots/README.md)：仓库对外唯一二进制与装配层（CLI / TUI / REST / MCP），负责读取配置、环境变量与模板并装配子系统。
  - [botgate/](./botgate/README.md)：纯 Go 嵌入式确定性编排微内核库，仅暴露根包，不读取配置文件或环境变量。
  - `contract/`：零业务依赖的统一插件与步骤契约。
  - `templates/`：零外部依赖的官方示例模板嵌入模块（仅嵌入 `.star` 流水线脚本，供 `hbots` 单一来源复用）。
- **平级业务子系统**（彼此禁止互相 import，由静态 lint 与 CI 强制隔离）
  - `auth/`：统一 Human / Bot 身份与角色模型、网关验票换签与不可变请求指纹。
  - `secret/`：加密密钥存储与不透明句柄提供器。
  - `httpclient/`：HTTPS 出站传输与密钥句柄注入。
  - `notify/`：按主体或角色路由的通知与内置 Inbox。
  - `ticket/`：通用工单状态机与状态变更事件。
  - `cron/`：进程内定时轮询调度。

### 路线图（规划中）

以下连接器与起步套件为规划方向，尚未在当前仓库作为独立服务实现：

- **外部系统连接器插件（Connector Plugins）**：`BotOnePassword`（1Password 密钥管理）、`BotGitHubFlow`（GitHub 受控操作）、`BotNotify`（钉钉 / 飞书 / Slack 通知对接）。
- **轻量起步伴生服务（Starter Kit）**：`BotDrive`（受控文件服务）、`BotDevs`（按配额管理的 Docker 服务）、`BotCalendar`（任务排期与提醒唤醒）。

## 许可证（License）

本项目按 MIT 与 Apache-2.0 双许可发布，使用者可任选其一；外部贡献默认同样按该双许可发布，无需额外签署 CLA。

Licensed under either of:

* Apache License, Version 2.0 ([LICENSE-APACHE](LICENSE-APACHE) or https://www.apache.org/licenses/LICENSE-2.0)
* MIT license ([LICENSE-MIT](LICENSE-MIT) or https://opensource.org/licenses/MIT)

at your option.

### Contribution

Unless you explicitly state otherwise, any contribution intentionally submitted for inclusion in the work by you, as defined in the Apache-2.0 license, shall be dual licensed as above, without any additional terms or conditions.
