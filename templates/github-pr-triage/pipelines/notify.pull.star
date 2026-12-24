pipeline(
    name = "notify.pull",
    kind = "query",
    mode = "sync",
    description = "拉取当前主体或所属角色的收件箱通知消息",
    inputs = {
        "to": "可选目标信箱（留空为本人，或 role:<role>）",
    },
)

def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True

def run(ctx, inputs, env):
    return env.notify.pull(to = inputs.get("to", ""))
