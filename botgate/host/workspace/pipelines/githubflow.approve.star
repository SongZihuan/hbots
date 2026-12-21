pipeline(
    name = "githubflow.approve",
    kind = "command",
    mode = "sync",
    description = "将 pending 审批锁标记为 approved",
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
    return env.githubflow.approve(
        flow_id = inputs["flow_id"],
        reason = inputs.get("reason", ""),
    )
