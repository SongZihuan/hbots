pipeline(
    name = "cron.list",
    kind = "query",
    mode = "sync",
    description = "列出已注册的 Cron 定时调度任务",
)

def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True

def run(ctx, inputs, env):
    return env.cron.list()
