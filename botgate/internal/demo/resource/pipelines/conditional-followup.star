pipeline(
    name = "conditional-followup",
    kind = "command",
    mode = "async",
    description = "异步等待客户回复事件；超时则发送跟进通知，收到事件则自动取消",
    inputs = {"wait_duration": "string", "thread_id": "string"},
)

def guard(ctx, inputs, env):
    env.auth.verify(
        token = ctx.secret("runner", "token"),
        allowed = ["sales-bot"],
    )
    return True

def run(ctx, inputs, env):
    actor = ctx.var("runner", "actor_id")
    evt = ctx.wait_event(
        event = "webhook.customer_replied",
        match_key = inputs["thread_id"],
        timeout = inputs["wait_duration"],
    )
    if evt != None:
        env.channel.send(
            to = actor,
            kind = "run_cancelled",
            payload = {
                "reason": "cancelled_by_event",
                "message": "客户已提前回复，已自动取消跟进定时器。",
                "event": evt,
            },
        )
        return {"status": "cancelled"}

    env.channel.send(
        to = actor,
        kind = "run_triggered",
        payload = {
            "reason": "timeout_reached",
            "message": "等待超时，客户未回复，请决定是否发送跟进消息。",
        },
    )
    return {"status": "triggered"}
