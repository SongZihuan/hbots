pipeline(
    name = "githubflow.accept",
    kind = "command",
    mode = "sync",
    description = "校验 GitHub Webhook 签名并按 delivery_id 幂等落库",
    inputs = {"payload": "string", "signature": "string", "event": "string", "delivery_id": "string"},
)

def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    ctx.assert(inputs.get("payload") != "", "missing payload")
    ctx.assert(inputs.get("signature") != "", "missing signature")
    ctx.assert(inputs.get("event") != "", "missing event")
    ctx.assert(inputs.get("delivery_id") != "", "missing delivery_id")
    return True

def run(ctx, inputs, env):
    # Webhook secret 只以 SecretRef 传入；禁止从 inputs 接收明文密钥。
    return env.githubflow.accept(
        secret = ctx.secret("env", "GITHUB_WEBHOOK_SECRET"),
        payload = inputs["payload"],
        signature = inputs["signature"],
        event = inputs["event"],
        delivery_id = inputs["delivery_id"],
    )
