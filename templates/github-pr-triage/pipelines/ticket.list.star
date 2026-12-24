pipeline(
    name = "ticket.list",
    kind = "query",
    mode = "sync",
    description = "查询审批工单列表（管理员工作台使用）",
    inputs = {
        "status": "可选状态过滤（pending/approved/rejected）",
        "approver_role": "可选审批角色过滤",
    },
)

def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"), role = "admin")
    return True

def run(ctx, inputs, env):
    return env.ticket.list(
        status = inputs.get("status", ""),
        approver_role = inputs.get("approver_role", ""),
    )
