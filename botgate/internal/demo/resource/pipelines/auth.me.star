pipeline(
    name = "auth.me",
    kind = "query",
    mode = "sync",
    description = "查看当前 Token 对应的身份、角色与渠道配置",
)

def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True

def run(ctx, inputs, env):
    return env.auth.me(token = ctx.secret("runner", "token"))
