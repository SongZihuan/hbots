# Notify 插件

`plugins/notify` 是 `pkg/services/notify` 的薄插件壳，向 Starlark 暴露人审出站推送、回调验签和无公网地址 Agent 的收件箱拉取。微内核 `internal/engine` 与 `pkg/gate` 不感知用户、鉴权或通知实现。

## 注册的 Steps

| Step | 只读 | 作用 |
| :--- | :--- | :--- |
| `env.notify.send` | 否 | 只向配置的 `webhook_url` POST；成功后再写入目标收件箱。未传 `idempotency_key` 时按 `to`/`kind`/`payload` 派生，避免重试重复外发或落库 |
| `env.notify.verify` | 是 | 校验回调时间窗签名，解析 JSON，并对敏感字段脱敏 |
| `env.notify.pull` | 是 | 仅返回 `vars.runner.actor_id` 自己的事件；请求他人 `target_id` 会得到未授权 |

出站 payload 会走 notify 脱敏：`token`、`secret` 等敏感键变为 `[REDACTED]`，`SecretRef` 只保留 `<secret:...>` 引用。插件不会在投递前解包密文。出站地址只读取插件配置的 `webhook_url`，忽略调用方传入的 `url` 与流水线 inputs 中的同名参数。

## 配置

```yaml
plugins:
  notify:
    enabled: true
    config:
      db_path: ./data/notify.db
      adapter: webhook          # webhook / local / dingtalk / feishu / slack
      webhook_url: ""           # 唯一出站地址；调用方不能覆盖。adapter=local 时只写本地收件箱
      action_url: ""            # 写入 payload.action_url，作为审批操作入口
      signing_secret_env: NOTIFY_SIGNING_SECRET
      timeout: 10s
      max_attempts: 3
```

不要把 `signing_secret` 写进仓库或 `config.yaml`。进程启动前导出环境变量即可：

```bash
export NOTIFY_SIGNING_SECRET='replace-with-local-dev-secret'
```

未配置密钥时仍可投递，但请求不带签名头，`notify.verify` 也会失败。

## 流水线示例

人审推送（command）：

```python
env.notify.send(
    to = "ops-lead",
    kind = "approval",
    payload = {
        "work_id": w["work_id"],
        "prompt": prompt,
        "fields": {"decision": "string", "comment": "string"},
    },
)
```

无公网 Agent 拉取（query）：

```python
return env.notify.pull(after = inputs.get("after", ""), limit = 50)
```

回调验签（query，`body` 必须是参与签名的原始 JSON 字符串）：

```python
return env.notify.verify(
    body = inputs["body"],
    timestamp = inputs["timestamp"],
    signature = inputs["signature"],
)
```

工作区模板提供 `notify.send` / `notify.pull`；Demo 工作区另外提供 `notify.verify`。接收方可用同一密钥调用 `pkg/services/notify.VerifyRequest` 校验出站 POST。
