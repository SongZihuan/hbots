pipeline(
    name = "auth.me",
    kind = "query",
    mode = "sync",
    description = "返回当前已认证主体的身份与角色信息",
)

def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True

def run(ctx, inputs, env):
    return env.auth.me(token = ctx.secret("runner", "token"))
