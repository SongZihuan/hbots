pipeline(
    name = "githubflow.emit",
    kind = "command",
    mode = "sync",
    description = "由 GitHubFlow 轮询器在 PR/CI 状态变化时唤醒挂起的流水线",
    inputs = {"event": "string", "match_key": "string"},
)

def guard(ctx, inputs, env):
    env.auth.verify(
        token = ctx.secret("runner", "token"),
        role = "githubflow",
    )
    ev = inputs.get("event", "")
    ctx.assert(ev.startswith("githubflow."), "githubflow.emit only permits githubflow.* events")
    return True

def run(ctx, inputs, env):
    return env.sys.emit_event(
        event = inputs.get("event", ""),
        match_key = inputs.get("match_key", ""),
        payload = inputs.get("payload", {}),
    )
