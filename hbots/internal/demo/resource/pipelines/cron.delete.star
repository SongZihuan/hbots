pipeline(
    name = "cron.delete",
    kind = "command",
    mode = "sync",
    description = "删除当前身份拥有的 Cron 定时任务",
)

def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True

def run(ctx, inputs, env):
    return env.cron.delete(
        schedule_id = inputs.get("schedule_id", ""),
        owner = ctx.var("runner", "actor_id"),
    )
