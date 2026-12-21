pipeline(
    name = "githubflow.reject",
    kind = "command",
    mode = "sync",
    description = "驳回审批锁；仅放行闭环工单通知触发 Bot",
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
    to = rec.get("bot_target", "")
    if to == "":
        to = rec.get("requester", "")
    if to != "" and (rec.get("auto_settle") == True or rec.get("mode") == "release" or rec.get("bot_target", "") != "" or rec.get("requester", "") != ""):
        env.notify.send(
            to = to,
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
