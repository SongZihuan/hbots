pipeline(
    name = "send-notice",
    kind = "command",
    mode = "async",
    description = "发起带人工审批的通知请求，挂起等待主管批复后唤醒发送者",
    inputs = {"to": "string", "subject": "string", "body": "string"},
)

def guard_request(ctx, inputs, env):
    env.auth.verify(
        token = ctx.secret("runner", "token"),
        allowed = ["sales-bot", "ops-lead"],
    )
    ctx.assert(inputs.get("to") != "", "missing recipient")
    return True

def run_request(ctx, inputs, env):
    actor = ctx.var("runner", "actor_id")
    prompt = "Actor [%s] 申请发送通知给 %s，主题：%s" % (actor, inputs["to"], inputs["subject"])
    w = env.work.create(
        assignee = "ops-lead",
        prompt = prompt,
        fields = {"decision": "string", "comment": "string"},
        timeout = "2h",
    )
    env.notify.approval(
        to = "ops-lead",
        work_id = w["work_id"],
        prompt = prompt,
        params = {
            "to": inputs["to"],
            "subject": inputs["subject"],
            "body": inputs["body"],
        },
        fields = {"decision": "string", "comment": "string"},
    )
    env.channel.send(
        to = "ops-lead",
        kind = "work_assigned",
        payload = {"work_id": w["work_id"], "prompt": prompt},
    )

    reply = ctx.wait_event(
        event = "work.replied",
        match_key = w["work_id"],
        timeout = "2h",
    )
    if reply == None:
        env.channel.send(to = actor, kind = "run_failed", payload = {"error": "approval timed out"})
        return {"status": "timed_out"}

    if reply.get("decision") != "approve":
        env.channel.send(to = actor, kind = "run_cancelled", payload = {"reason": "rejected", "reply": reply})
        return {"status": "rejected"}

    comment = reply.get("comment", "")
    ctx.log("[DELIVERED] to=%s subject=%s note=%s" % (inputs["to"], inputs["subject"], comment))
    env.notify.send(
        to = actor,
        kind = "run_completed",
        payload = {
            "reason": "notice_delivered",
            "message": "通知已批准并发送给 %s（审批备注：%s）" % (inputs["to"], comment),
        },
    )
    env.channel.send(
        to = actor,
        kind = "run_completed",
        payload = {
            "reason": "notice_delivered",
            "message": "通知已批准并发送给 %s（审批备注：%s）" % (inputs["to"], comment),
        },
    )
    return {"status": "delivered", "comment": comment}
