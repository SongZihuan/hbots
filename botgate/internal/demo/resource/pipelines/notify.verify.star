pipeline(
    name = "notify.verify",
    kind = "query",
    mode = "sync",
    description = "校验入站 Notify 回调签名并返回脱敏后的结构化载荷",
    inputs = {"body": "string", "timestamp": "string", "signature": "string"},
)

def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True

def run(ctx, inputs, env):
    return env.notify.verify(
        body = inputs["body"],
        timestamp = inputs["timestamp"],
        signature = inputs["signature"],
    )
