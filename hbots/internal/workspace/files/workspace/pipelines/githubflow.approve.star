pipeline(
    name = "githubflow.approve",
    kind = "command",
    mode = "sync",
    description = "批准审批锁；仅 github.release 放行闭环会自动二次校验并静默合并",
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
    rec = env.githubflow.approve(
        flow_id = inputs["flow_id"],
        reason = inputs.get("reason", ""),
    )
    if rec.get("auto_settle") == True or rec.get("mode") == "release":
        return env.githubflow.settle(
            flow_id = inputs["flow_id"],
            token = ctx.secret("env", "GITHUB_TOKEN"),
        )
    return rec
