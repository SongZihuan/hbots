pipeline(
    name = "githubflow.get",
    kind = "query",
    mode = "sync",
    description = "按 flow_id 读取审批锁与当前状态",
    inputs = {"flow_id": "string"},
)

def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    ctx.assert(inputs.get("flow_id") != "", "missing flow_id")
    return True

def run(ctx, inputs, env):
    return env.githubflow.get(flow_id = inputs["flow_id"])
