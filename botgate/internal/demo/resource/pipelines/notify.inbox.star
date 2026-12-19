pipeline(
    name = "notify.inbox",
    kind = "query",
    mode = "sync",
    description = "按游标拉取当前身份的 Notify 事件收件箱",
)

def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True

def run(ctx, inputs, env):
    return env.notify.inbox(
        after = inputs.get("after", ""),
        limit = inputs.get("limit", 50),
    )
