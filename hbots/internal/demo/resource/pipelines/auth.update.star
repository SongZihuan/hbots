pipeline(
    name = "auth.update",
    kind = "command",
    mode = "sync",
    description = "更新当前身份的名称、渠道类型或 webhook_url",
)

def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True

def run(ctx, inputs, env):
    kwargs = {"token": ctx.secret("runner", "token")}
    if "name" in inputs:
        kwargs["name"] = inputs["name"]
    if "channel_type" in inputs:
        kwargs["channel_type"] = inputs["channel_type"]
    if "webhook_url" in inputs:
        kwargs["webhook_url"] = inputs["webhook_url"]
    return env.auth.update(**kwargs)
