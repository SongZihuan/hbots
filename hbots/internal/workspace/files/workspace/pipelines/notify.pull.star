pipeline(
    name = "notify.pull",
    kind = "query",
    mode = "sync",
    description = "按当前身份拉取 Notify 事件收件箱",
)

def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True

def run(ctx, inputs, env):
    return env.notify.pull(
        after = inputs.get("after", ""),
        limit = inputs.get("limit", 50),
    )
