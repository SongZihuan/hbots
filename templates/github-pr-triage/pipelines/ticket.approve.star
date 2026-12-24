pipeline(
    name = "ticket.approve",
    kind = "command",
    mode = "sync",
    description = "批准待审工单并触发 ticket.approved 唤醒等待中的合并流水线",
    inputs = {
        "id": "工单 ID",
        "note": "可选审批备注",
    },
)

def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"), role = "admin")
    ctx.assert(type(inputs.get("id", "")) == "string" and inputs.get("id", "").strip() != "", "id is required")
    return True

def run(ctx, inputs, env):
    res = env.ticket.approve(id = inputs["id"], note = inputs.get("note", ""))
    env.sys.emit_event(
        event = "ticket.approved",
        match_key = res["id"],
        payload = res,
    )
    return res
