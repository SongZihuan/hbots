pipeline(
    name = "ticket.reject",
    kind = "command",
    mode = "sync",
    description = "驳回待审工单并通知提交方",
    inputs = {
        "id": "工单 ID",
        "note": "可选驳回原因",
    },
)

def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"), role = "admin")
    ctx.assert(type(inputs.get("id", "")) == "string" and inputs.get("id", "").strip() != "", "id is required")
    return True

def run(ctx, inputs, env):
    res = env.ticket.reject(id = inputs["id"], note = inputs.get("note", ""))
    env.sys.emit_event(
        event = "ticket.rejected",
        match_key = res["id"],
        payload = res,
    )
    snap = res.get("snapshot")
    if type(snap) == "dict":
        notify_to = snap.get("notify_to", "")
        if type(notify_to) == "string" and notify_to != "":
            env.notify.send(
                to = notify_to,
                kind = "pr.triage.approval_rejected",
                payload = {
                    "ticket_id": res["id"],
                    "repo": snap.get("repo", ""),
                    "pr_number": snap.get("pr_number", 0),
                    "head_sha": snap.get("head_sha", ""),
                    "decided_by": res.get("decided_by", ""),
                    "note": inputs.get("note", ""),
                },
            )
    return res
