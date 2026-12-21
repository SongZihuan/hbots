pipeline(
    name = "webhook.emit",
    kind = "command",
    mode = "sync",
    description = "向等待中的异步流水线派发 webhook.* 外部事件",
    inputs = {"event": "string", "match_key": "string"},
)

def guard(ctx, inputs, env):
    env.auth.verify(
        token = ctx.secret("runner", "token"),
        role = "webhook",
    )
    ev = inputs.get("event", "")
    ctx.assert(ev.startswith("webhook."), "webhook.emit only permits webhook.* events")
    return True

def run(ctx, inputs, env):
    return env.sys.emit_event(
        event = inputs.get("event", ""),
        match_key = inputs.get("match_key", ""),
        payload = inputs.get("payload", {}),
    )
