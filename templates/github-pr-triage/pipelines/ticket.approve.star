pipeline(
    name = "ticket.approve",
    kind = "command",
    mode = "sync",
    description = "批准待审工单并触发 ticket.approved 与 ticket.decided 唤醒等待中的合并流水线",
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
    ticket_id = inputs["id"].strip()
    note = inputs.get("note", "")
    current = env.ticket.get(id = ticket_id)
    if type(current) == "dict" and current.get("status", "") == "approved":
        res = current
    else:
        res = env.ticket.approve(id = ticket_id, note = note)
    env.sys.emit_event(
        event = "ticket.approved",
        match_key = res["id"],
        payload = res,
    )
    decision_payload = dict(res)
    decision_payload["decision"] = "approved"
    decision_payload["reason"] = note
    env.sys.emit_event(
        event = "ticket.decided",
        match_key = res["id"],
        payload = decision_payload,
    )
    return res
