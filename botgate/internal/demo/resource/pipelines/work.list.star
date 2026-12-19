pipeline(
    name = "work.list",
    kind = "query",
    mode = "sync",
    description = "查看分配给当前身份的待办审批工单",
)

def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True

def run(ctx, inputs, env):
    return env.work.list(
        assignee = ctx.var("runner", "actor_id"),
        all = inputs.get("all", False),
    )
