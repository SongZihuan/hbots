pipeline(
    name = "githubflow.lock",
    kind = "command",
    mode = "sync",
    description = "为已钉死仓库写入审批锁，锁定 PR/SHA/环境或发版 tag",
    inputs = {"action": "string", "pr_number": "int", "head_sha": "string", "environment": "string", "release_tag": "string", "flow_id": "string", "delivery_id": "string"},
)

def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    ctx.assert(inputs.get("action") in ["merge", "release"], "invalid action")
    ctx.assert(inputs.get("head_sha") != "", "missing head_sha")
    ctx.assert(inputs.get("action") != "merge" or inputs.get("pr_number", 0) > 0, "missing pr_number")
    ctx.assert(inputs.get("action") != "release" or inputs.get("release_tag") != "", "missing release_tag")
    return True

def run(ctx, inputs, env):
    # owner/name 写在流水线内，禁止从 inputs 透传仓库。
    return env.githubflow.lock(
        owner = "example",
        name = "demo",
        action = inputs["action"],
        pr_number = inputs.get("pr_number", 0),
        head_sha = inputs["head_sha"],
        environment = inputs.get("environment", ""),
        release_tag = inputs.get("release_tag", ""),
        flow_id = inputs.get("flow_id", ""),
        delivery_id = inputs.get("delivery_id", ""),
    )
