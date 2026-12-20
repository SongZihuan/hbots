pipeline(
    name = "githubflow.ci",
    kind = "query",
    mode = "sync",
    description = "读取已钉死仓库的 PR 与 CI 状态；仓库身份不接受调用方覆盖",
    inputs = {"pr_number": "int"},
)

def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    ctx.assert(inputs.get("pr_number", 0) > 0, "missing pr_number")
    return True

def run(ctx, inputs, env):
    # owner/name 写在流水线内，禁止从 inputs 透传仓库或 API 地址。
    # Token 只以 SecretRef 传入；禁止从 inputs 接收明文或 API 地址。
    return env.githubflow.ci(
        owner = "example",
        name = "demo",
        pr_number = inputs["pr_number"],
        token = ctx.secret("env", "GITHUB_TOKEN"),
    )
