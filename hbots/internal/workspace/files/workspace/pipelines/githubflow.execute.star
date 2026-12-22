pipeline(
    name = "githubflow.execute",
    kind = "command",
    mode = "sync",
    description = "在审批通过后按锁定 SHA 执行合并或发版",
    inputs = {"flow_id": "string", "merge_method": "string"},
)

def guard(ctx, inputs, env):
    env.auth.verify(
        token = ctx.secret("runner", "token"),
        allowed = ["role:ops-approver", "role:admin"],
    )
    ctx.assert(inputs.get("flow_id") != "", "missing flow_id")
    ctx.assert(inputs.get("merge_method", "squash") in ["merge", "squash", "rebase"], "invalid merge_method")
    return True

def run(ctx, inputs, env):
    # Token 只以 SecretRef 传入；禁止从 inputs 接收明文或 API 地址。
    return env.githubflow.execute(
        flow_id = inputs["flow_id"],
        token = ctx.secret("env", "GITHUB_TOKEN"),
        merge_method = inputs.get("merge_method", "squash"),
    )
