pipeline(
    name = "ticket.reject",
    kind = "command",
    mode = "sync",
    description = "驳回待审工单并触发 ticket.rejected 与 ticket.decided 立即唤醒等待中的合并流水线",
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
    note = inputs.get("note", "")
    res = env.ticket.reject(id = inputs["id"], note = note)
    env.sys.emit_event(
        event = "ticket.rejected",
        match_key = res["id"],
        payload = res,
    )
    decision_payload = dict(res)
    decision_payload["decision"] = "rejected"
    decision_payload["reason"] = note
    env.sys.emit_event(
        event = "ticket.decided",
        match_key = res["id"],
        payload = decision_payload,
    )
    return res
