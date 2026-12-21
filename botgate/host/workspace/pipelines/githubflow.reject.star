pipeline(
    name = "githubflow.reject",
    kind = "command",
    mode = "sync",
    description = "驳回放行工单，并向触发 Bot 推送结构化原因",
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
    rec = env.githubflow.reject(
        flow_id = inputs["flow_id"],
        reason = inputs.get("reason", ""),
    )
    env.notify.send(
        to = rec.get("bot_target", rec.get("requester", "")),
        kind = "pr_release_failed",
        payload = {
            "flow_id": rec["flow_id"],
            "repo": "%s/%s" % (rec["owner"], rec["repo"]),
            "pr_number": rec["pr_number"],
            "head_sha": rec["head_sha"],
            "reason": "human_rejected",
            "details": inputs.get("reason", ""),
        },
    )
    return rec
