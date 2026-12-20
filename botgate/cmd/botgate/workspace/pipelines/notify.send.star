pipeline(
    name = "notify.send",
    kind = "command",
    mode = "sync",
    description = "向人类审批者或 Bot 发出站通知，并写入对方可拉取的收件箱",
    inputs = {"to": "string", "kind": "string", "url": "string", "payload": "dict"},
)

def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    ctx.assert(inputs.get("to") != "", "missing recipient")
    return True

def run(ctx, inputs, env):
    kwargs = {
        "to": inputs["to"],
        "kind": inputs.get("kind", "approval"),
        "payload": inputs.get("payload", {}),
    }
    if inputs.get("url"):
        kwargs["url"] = inputs["url"]
    return env.notify.send(**kwargs)
