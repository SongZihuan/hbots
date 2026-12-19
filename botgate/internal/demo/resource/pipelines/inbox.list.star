pipeline(
    name = "inbox.list",
    kind = "query",
    mode = "sync",
    description = "查询当前身份收件箱中的异步通知消息",
)

def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True

def run(ctx, inputs, env):
    return env.inbox.list(
        target_id = ctx.var("runner", "actor_id"),
        after = inputs.get("after", ""),
        limit = inputs.get("limit", 50),
    )
