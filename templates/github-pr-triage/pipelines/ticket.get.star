pipeline(
    name = "ticket.get",
    kind = "query",
    mode = "sync",
    description = "查看单个审批工单详情与不可篡改快照",
    inputs = {
        "id": "工单 ID",
    },
)

def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"), role = "admin")
    ctx.assert(type(inputs.get("id", "")) == "string" and inputs.get("id", "").strip() != "", "id is required")
    return True

def run(ctx, inputs, env):
    return env.ticket.get(id = inputs["id"])
