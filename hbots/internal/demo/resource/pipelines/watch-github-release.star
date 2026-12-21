pipeline(
    name = "watch-github-release",
    kind = "command",
    mode = "async",
    description = "零 Token 哨兵：拉取 GitHub 最新 Release 并在版本变化时唤醒通知",
    inputs = {"repo": "string"},
)

def guard(ctx, inputs, env):
    env.auth.verify(
        token = ctx.secret("runner", "token"),
        allowed = ["sales-bot", "ops-lead"],
    )
    return True

def run(ctx, inputs, env):
    actor = ctx.var("runner", "actor_id")
    repo = inputs["repo"]
    resp = env.http.get(url = "https://api.github.com/repos/%s/releases/latest" % repo)
    tag = resp["json"]["tag_name"]

    cursor_key = "gh_release_%s" % repo
    prev = env.kv.get(key = cursor_key)
    if prev.get("found") and prev.get("value") == tag:
        return {"changed": False, "tag": tag}

    env.kv.set(key = cursor_key, value = tag)
    env.channel.send(
        to = actor,
        kind = "new_release",
        payload = {
            "reason": "new_release",
            "message": "发现新版本：%s -> %s" % (repo, tag),
            "tag": tag,
        },
    )
    return {"changed": True, "tag": tag}
