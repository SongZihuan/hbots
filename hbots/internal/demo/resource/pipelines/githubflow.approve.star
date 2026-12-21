pipeline(
    name = "githubflow.approve",
    kind = "command",
    mode = "sync",
    description = "批准放行工单后二次校验锁定 SHA，通过则静默合并",
    inputs = {"flow_id": "string", "reason": "string"},
)

def guard(ctx, inputs, env):
    env.auth.verify(
        token = ctx.secret("runner", "token"),
        allowed = ["role:ops-approver", "role:admin"],
    )
    ctx.assert(inputs.get("flow_id") != "", "missing flow_id")
    return True

def run(ctx, inputs, env):
    env.githubflow.approve(
        flow_id = inputs["flow_id"],
        reason = inputs.get("reason", ""),
    )
    return env.githubflow.settle(
        flow_id = inputs["flow_id"],
        token = ctx.secret("env", "GITHUB_TOKEN"),
    )
