pipeline(
    name = "cron.create",
    kind = "command",
    mode = "sync",
    description = "创建一个定时触发目标流水线的 Cron 调度任务",
)

def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True

def run(ctx, inputs, env):
    kwargs = {
        "pipeline": inputs.get("pipeline", ""),
        "cron": inputs.get("cron", ""),
        "owner": ctx.var("runner", "actor_id"),
    }
    if "inputs" in inputs:
        kwargs["inputs"] = inputs["inputs"]
    return env.cron.create(**kwargs)
