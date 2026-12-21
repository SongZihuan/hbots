pipeline(
    name = "quick-echo",
    kind = "command",
    mode = "sync",
    description = "同步回显测试流水线，验证身份鉴权与日志输出",
    inputs = {"text": "string"},
)

def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True

def run(ctx, inputs):
    actor = ctx.var("runner", "actor_id")
    msg = "echo from %s: %s" % (actor, inputs.get("text", ""))
    ctx.log(msg)
    return {"message": msg}
