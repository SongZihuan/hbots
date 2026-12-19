pipeline(
    name = "work.reply",
    kind = "command",
    mode = "sync",
    description = "回复审批工单并触发 work.replied 事件唤醒挂起的流水线",
)

def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True

def run(ctx, inputs, env):
    kwargs = {
        "assignee": ctx.var("runner", "actor_id"),
        "work_id": inputs.get("work_id", ""),
    }
    if "reply" in inputs:
        kwargs["reply"] = inputs["reply"]
    res = env.work.reply(**kwargs)
    env.sys.emit_event(
        event = "work.replied",
        match_key = res["work_id"],
        run_id = res["run_id"],
        payload = res["reply"],
    )
    return res
