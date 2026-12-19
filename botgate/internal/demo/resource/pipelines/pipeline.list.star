pipeline(
    name = "pipeline.list",
    kind = "query",
    mode = "sync",
    description = "列出当前服务已加载的所有 Starlark 流水线及其元数据",
)

def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True

def run(ctx, inputs, env):
    return env.sys.list_pipelines()
