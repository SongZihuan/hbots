pipeline(
    name = "pipeline.list",
    kind = "query",
    mode = "sync",
    description = "列出当前已加载的流水线清单",
)

def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True

def run(ctx, inputs, env):
    return env.sys.list_pipelines()
