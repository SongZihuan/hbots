pipeline(
    name = "github.release",
    kind = "command",
    mode = "sync",
    description = "受理 PR 放行并立即返回 flow_id；仓库身份钉死在流水线内",
    inputs = {"pr_number": "int", "merge_method": "string"},
)

def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    ctx.assert(inputs.get("pr_number", 0) > 0, "missing pr_number")
    ctx.assert(inputs.get("merge_method", "squash") in ["merge", "squash", "rebase"], "invalid merge_method")
    return True

def run(ctx, inputs, env):
    # owner/name 写在流水线内，禁止从 inputs 透传仓库或 API 地址。
    return env.githubflow.release(
        owner = "example",
        name = "demo",
        pr_number = inputs["pr_number"],
        merge_method = inputs.get("merge_method", "squash"),
        token = ctx.secret("env", "GITHUB_TOKEN"),
        bot_target = ctx.var("runner", "actor_id"),
        approver_target = "human-approver",
    )
