pipeline(
    name = "github.pr.approval_merge",
    kind = "command",
    mode = "async",
    description = "高风险 PR 创建审批工单、等待 ticket.decided 决策事件、批准后二次核对 head_sha 执行合并",
    inputs = {
        "repo": "目标仓库（owner/name）",
        "pr_number": "Pull Request 编号",
        "head_sha": "审批锁定的提交 SHA",
        "api_base_url": "可选 GitHub API Base URL（默认 https://api.github.com）",
        "merge_method": "可选合并方式（默认 squash）",
        "approval_timeout": "可选审批等待超时（默认 24h）",
        "approver_role": "可选审批角色（默认 admin）",
        "notify_to": "提交方回执通知目标",
        "submitted_by": "提交者标识",
        "pr_title": "PR 标题",
        "pr_url": "PR 链接",
        "total_changes": "总变更行数",
        "max_auto_merge_lines": "自动合并变更行数阈值",
        "changed_files": "变更文件列表",
        "touched_sensitive": "命中的敏感路径文件列表",
        "reasons": "触发人工审批的原因列表",
        "job_name": "可选，由手动 poll 经 cron 拉起时传入，启动后注销该一次性任务",
        "manual": "可选，管理员手动触发时设为 true",
    },
)

DEFAULT_API_BASE_URL = "https://api.github.com"
DEFAULT_MERGE_METHOD = "squash"
DEFAULT_APPROVAL_TIMEOUT = "24h"
DEFAULT_APPROVER_ROLE = "admin"
DEFAULT_REJECTION_REASON = "approval rejected"

def guard(ctx, inputs, env):
    if inputs.get("manual", False):
        env.auth.verify(token = ctx.secret("runner", "token"), role = "admin")
    else:
        env.cron.verify(token = ctx.secret("runner", "cron_token"))
    ctx.assert(helper_valid_repo(inputs.get("repo", "")), "repo must be formatted as owner/name")
    ctx.assert(helper_parse_int(inputs.get("pr_number", 0), 0) > 0, "pr_number must be a positive integer")
    ctx.assert(helper_valid_sha(inputs.get("head_sha", "")), "head_sha is required")
    base_url = helper_normalize_base_url(inputs.get("api_base_url", DEFAULT_API_BASE_URL))
    ctx.assert(base_url.startswith("https://"), "api_base_url must use https://")
    return True

def run(ctx, inputs, env):
    job_name = inputs.get("job_name", "")
    if type(job_name) == "string" and job_name.strip() != "":
        env.cron.unregister(name = job_name.strip())
    repo = inputs["repo"].strip()
    pr_number = helper_parse_int(inputs["pr_number"], 0)
    pr_str = str(pr_number)
    head_sha = inputs["head_sha"].strip()
    base_url = helper_normalize_base_url(inputs.get("api_base_url", DEFAULT_API_BASE_URL))
    merge_method = inputs.get("merge_method", DEFAULT_MERGE_METHOD)
    approval_timeout = inputs.get("approval_timeout", DEFAULT_APPROVAL_TIMEOUT)
    approver_role = inputs.get("approver_role", DEFAULT_APPROVER_ROLE)
    notify_to = inputs.get("notify_to", "")
    submitted_by = inputs.get("submitted_by", "")
    if notify_to == "" and submitted_by != "":
        notify_to = "user:" + submitted_by
    if notify_to == "":
        notify_to = "role:" + approver_role

    total_changes = helper_parse_int(inputs.get("total_changes", 0), 0)
    max_lines = helper_parse_int(inputs.get("max_auto_merge_lines", 200), 200)
    touched_sensitive = inputs.get("touched_sensitive", [])
    changed_files = inputs.get("changed_files", [])
    reasons = inputs.get("reasons", [])

    # 1. 创建包含不可篡改结构化快照的审批工单，送入 admin 审批信箱
    summary = "PR #" + pr_str + " (" + repo + ") 需要审批合并（变更 " + str(total_changes) + " 行）"
    snapshot = {
        "repo": repo,
        "pr_number": pr_number,
        "head_sha": head_sha,
        "pr_title": inputs.get("pr_title", ""),
        "pr_url": inputs.get("pr_url", ""),
        "total_changes": total_changes,
        "max_auto_merge_lines": max_lines,
        "touched_sensitive": touched_sensitive,
        "changed_files": changed_files,
        "reasons": reasons,
        "notify_to": notify_to,
        "submitted_by": submitted_by,
    }
    ticket = env.ticket.create(
        approver_role = approver_role,
        summary = summary,
        snapshot = snapshot,
    )
    ticket_id = ticket["id"]

    env.notify.send(
        to = "role:" + approver_role,
        kind = "pr.triage.approval_required",
        payload = {
            "ticket_id": ticket_id,
            "summary": summary,
            "repo": repo,
            "pr_number": pr_number,
            "head_sha": head_sha,
            "total_changes": total_changes,
            "touched_sensitive": touched_sensitive,
            "reasons": reasons,
        },
        actions = [
            {"label": "通过", "pipeline": "ticket.approve", "params": {"id": ticket_id}},
            {"label": "拒绝", "pipeline": "ticket.reject", "params": {"id": ticket_id}},
        ],
    )

    # 2. 发起 wait 前先通过 ticket.get 复核工单状态，防止决策事件早于 wait 到达而丢失
    ev = None
    pre_ticket = env.ticket.get(id = ticket_id)
    if type(pre_ticket) == "dict" and pre_ticket.get("status", "") in ["approved", "rejected"]:
        ev = pre_ticket
    else:
        # 持久化挂起，等待人类通过 TUI/客户端执行审批（批准或驳回均触发 ticket.decided）
        ev = ctx.wait_event(
            event = "ticket.decided",
            match_key = ticket_id,
            timeout = approval_timeout,
        )
        if ev == None:
            # 超时分支再次复核工单状态：若工单已决，按实际决策走合并或驳回，绝不误发超时回执
            post_ticket = env.ticket.get(id = ticket_id)
            if type(post_ticket) == "dict" and post_ticket.get("status", "") in ["approved", "rejected"]:
                ev = post_ticket

    # 在执行合并或发送任何回执前，检查同 (repo, pr_number, head_sha) 是否已出现更新的审批工单；
    # 此处刻意不调用 env.ticket.reject（保持 ticket 权限模型纯净，且避免 cron 链路无人类 actor 报错）：
    # poll 只以最新工单为权威状态，历史旧工单不会阻塞后续审批，旧审批流退出后也不会触发合并或发送过期回执。
    newer_ticket = helper_find_newer_ticket(env, ticket_id, repo, pr_number, head_sha)
    if newer_ticket != None:
        return {
            "action": "superseded",
            "ticket_id": ticket_id,
            "superseded_by": newer_ticket.get("id", ""),
            "superseded_status": newer_ticket.get("status", ""),
            "repo": repo,
            "pr_number": pr_number,
            "head_sha": head_sha,
        }

    if ev == None:
        env.notify.send(
            to = notify_to,
            kind = "pr.triage.approval_timeout",
            payload = {
                "ticket_id": ticket_id,
                "repo": repo,
                "pr_number": pr_number,
                "head_sha": head_sha,
            },
        )
        return {
            "action": "approval_timeout",
            "ticket_id": ticket_id,
            "repo": repo,
            "pr_number": pr_number,
            "head_sha": head_sha,
        }

    decision = ev.get("decision", "")
    if decision == "":
        decision = ev.get("status", "")
    if decision != "approved":
        reason = ev.get("decision_note", "")
        if type(reason) != "string" or reason.strip() == "":
            reason = ev.get("reason", "")
        if type(reason) != "string" or reason.strip() == "":
            reason = ev.get("note", "")
        if type(reason) != "string" or reason.strip() == "":
            reason = DEFAULT_REJECTION_REASON
        env.notify.send(
            to = notify_to,
            kind = "pr.triage.approval_rejected",
            payload = {
                "ticket_id": ticket_id,
                "repo": repo,
                "pr_number": pr_number,
                "head_sha": head_sha,
                "decided_by": ev.get("decided_by", ""),
                "reason": reason,
                "note": reason,
            },
        )
        return {
            "action": "approval_rejected",
            "ticket_id": ticket_id,
            "repo": repo,
            "pr_number": pr_number,
            "head_sha": head_sha,
            "decided_by": ev.get("decided_by", ""),
            "reason": reason,
        }

    headers = {
        "Accept": "application/vnd.github+json",
        "User-Agent": "hbots-github-pr-triage",
    }
    secret_headers = {
        "Authorization": ctx.secret_format("Bearer {}", ctx.secret("secret", "github_token")),
    }

    # 3. 审批后二次核对 PR 当前 head_sha，防止审批期间代码漂移（TOCTOU 防护）
    pr_resp = env.http.request(
        method = "GET",
        url = base_url + "/repos/" + repo + "/pulls/" + pr_str,
        headers = headers,
        secret_headers = secret_headers,
    )
    ctx.assert(pr_resp["status"] == 200, "failed to re-verify pull request before merge: HTTP " + str(pr_resp["status"]))
    pr_now = json.decode(pr_resp["body"])
    current_sha = ""
    head_obj = pr_now.get("head")
    if type(head_obj) == "dict":
        current_sha = head_obj.get("sha", "")

    if current_sha != head_sha:
        reject_payload = {
            "ticket_id": ticket_id,
            "repo": repo,
            "pr_number": pr_number,
            "expected_head_sha": head_sha,
            "actual_head_sha": current_sha,
            "approved_by": ev.get("decided_by", ""),
            "reason": "head_sha_changed",
            "error": "PR head_sha changed after approval; merge refused",
        }
        env.notify.send(
            to = notify_to,
            kind = "pr.triage.merge_rejected",
            payload = reject_payload,
        )
        env.notify.send(
            to = "role:" + approver_role,
            kind = "pr.triage.merge_rejected",
            payload = reject_payload,
        )
        return {
            "action": "merge_rejected",
            "ticket_id": ticket_id,
            "reason": "head_sha_changed",
            "expected_head_sha": head_sha,
            "actual_head_sha": current_sha,
        }

    # 4. 合并前再次确认未被同 (repo, pr_number, head_sha) 的更新工单取代，再带 sha 乐观锁执行 Merge；
    # 同样不调用 env.ticket.reject：poll 只以最新工单为权威状态，历史旧工单不会阻塞后续审批，旧审批流退出后也不会触发合并。
    newer_before_merge = helper_find_newer_ticket(env, ticket_id, repo, pr_number, head_sha)
    if newer_before_merge != None:
        return {
            "action": "superseded",
            "ticket_id": ticket_id,
            "superseded_by": newer_before_merge.get("id", ""),
            "superseded_status": newer_before_merge.get("status", ""),
            "repo": repo,
            "pr_number": pr_number,
            "head_sha": head_sha,
        }

    # 若同 head_sha 已被 github.pr.poll 幂等合并完成，直接退出以避免重复调用 merge 产生误报
    if pr_now.get("merged", False) == True:
        return {
            "action": "merged",
            "auto_merged": False,
            "already_merged": True,
            "ticket_id": ticket_id,
            "repo": repo,
            "pr_number": pr_number,
            "head_sha": head_sha,
            "merge_sha": pr_now.get("merge_commit_sha", ""),
        }

    merge_resp = env.http.request(
        method = "PUT",
        url = base_url + "/repos/" + repo + "/pulls/" + pr_str + "/merge",
        headers = {
            "Accept": "application/vnd.github+json",
            "Content-Type": "application/json",
            "User-Agent": "hbots-github-pr-triage",
        },
        secret_headers = secret_headers,
        body = {
            "sha": head_sha,
            "merge_method": merge_method,
        },
    )
    merge_data = {}
    if merge_resp["body"].strip() != "":
        merge_data = json.decode(merge_resp["body"])
        if type(merge_data) != "dict":
            merge_data = {}
    if merge_resp["status"] == 200 and merge_data.get("merged", False) == True:
        env.notify.send(
            to = notify_to,
            kind = "pr.triage.merged",
            payload = {
                "ticket_id": ticket_id,
                "repo": repo,
                "pr_number": pr_number,
                "head_sha": head_sha,
                "merge_sha": merge_data.get("sha", ""),
                "auto_merged": False,
                "approved_by": ev.get("decided_by", ""),
                "total_changes": total_changes,
                "touched_sensitive": touched_sensitive,
            },
        )
        return {
            "action": "merged",
            "auto_merged": False,
            "ticket_id": ticket_id,
            "repo": repo,
            "pr_number": pr_number,
            "head_sha": head_sha,
            "merge_sha": merge_data.get("sha", ""),
        }

    # 合并返回非 2xx（如 405/409）时，先重新 GET PR 状态做 TOCTOU 复查，避免并发合并已成功时误发 merge_failed
    if merge_resp["status"] < 200 or merge_resp["status"] >= 300:
        recheck = helper_recheck_merged_pr(env, base_url, repo, pr_str, head_sha, headers, secret_headers)
        if recheck != None:
            if recheck["state"] == "already_merged":
                return {
                    "action": "already_merged",
                    "merged": True,
                    "already_merged": True,
                    "auto_merged": False,
                    "ticket_id": ticket_id,
                    "repo": repo,
                    "pr_number": pr_number,
                    "head_sha": head_sha,
                    "merge_sha": recheck["merge_sha"],
                }
            env.notify.send(
                to = notify_to,
                kind = "pr.triage.merged_different_sha",
                payload = {
                    "ticket_id": ticket_id,
                    "approved_by": ev.get("decided_by", ""),
                    "repo": repo,
                    "pr_number": pr_number,
                    "head_sha": head_sha,
                    "locked_head_sha": head_sha,
                    "current_head_sha": recheck["current_head_sha"],
                    "merge_sha": recheck["merge_sha"],
                    "already_merged": True,
                    "reason": "head_changed",
                },
            )
            return {
                "action": "head_changed",
                "merged": True,
                "already_merged": True,
                "reason": "head_changed",
                "ticket_id": ticket_id,
                "repo": repo,
                "pr_number": pr_number,
                "locked_head_sha": head_sha,
                "current_head_sha": recheck["current_head_sha"],
                "merge_sha": recheck["merge_sha"],
            }

    env.notify.send(
        to = notify_to,
        kind = "pr.triage.merge_failed",
        payload = {
            "ticket_id": ticket_id,
            "repo": repo,
            "pr_number": pr_number,
            "head_sha": head_sha,
            "http_status": merge_resp["status"],
            "message": merge_data.get("message", "merge failed"),
        },
    )
    return {
        "action": "merge_failed",
        "ticket_id": ticket_id,
        "http_status": merge_resp["status"],
        "message": merge_data.get("message", "merge failed"),
    }

def helper_recheck_merged_pr(env, base_url, repo, pr_str, head_sha, headers, secret_headers):
    resp = env.http.request(
        method = "GET",
        url = base_url + "/repos/" + repo + "/pulls/" + pr_str,
        headers = headers,
        secret_headers = secret_headers,
    )
    if resp["status"] != 200 or resp["body"].strip() == "":
        return None
    pr_after = json.decode(resp["body"])
    if type(pr_after) != "dict":
        return None
    if pr_after.get("merged", False) != True:
        return None
    after_sha = ""
    head_obj = pr_after.get("head")
    if type(head_obj) == "dict":
        raw_sha = head_obj.get("sha", "")
        if type(raw_sha) == "string":
            after_sha = raw_sha.strip()
    raw_merge_sha = pr_after.get("merge_commit_sha", "")
    merge_sha = raw_merge_sha if type(raw_merge_sha) == "string" else ""
    if head_sha != "" and after_sha != head_sha:
        return {
            "state": "head_changed",
            "current_head_sha": after_sha,
            "merge_sha": merge_sha,
        }
    return {
        "state": "already_merged",
        "current_head_sha": after_sha,
        "merge_sha": merge_sha,
    }

def helper_find_newer_ticket(env, ticket_id, repo, pr_number, head_sha):
    listed = env.ticket.list(status = "", approver_role = "")
    if type(listed) != "dict":
        return None
    tickets = listed.get("tickets", [])
    if type(tickets) != "list":
        return None
    matching = []
    current_idx = -1
    current_created_at = ""
    for tk in tickets:
        if type(tk) != "dict":
            continue
        snap = tk.get("snapshot")
        if type(snap) != "dict":
            continue
        if snap.get("repo", "") == repo and helper_parse_int(snap.get("pr_number", 0), 0) == pr_number and snap.get("head_sha", "") == head_sha:
            idx = len(matching)
            matching.append(tk)
            if tk.get("id", "") == ticket_id:
                current_idx = idx
                raw_created = tk.get("created_at", "")
                if type(raw_created) == "string":
                    current_created_at = raw_created
    if current_idx < 0:
        return None
    newer = None
    for idx in range(len(matching)):
        tk = matching[idx]
        if tk.get("id", "") == ticket_id:
            continue
        cand_created = tk.get("created_at", "")
        if current_created_at != "" and type(cand_created) == "string" and cand_created != "":
            if cand_created > current_created_at:
                newer = tk
            elif cand_created == current_created_at and idx > current_idx:
                newer = tk
        elif idx > current_idx:
            newer = tk
    return newer

def helper_valid_repo(repo):
    if type(repo) != "string":
        return False
    s = repo.strip()
    if s == "" or " " in s or ".." in s or "://" in s:
        return False
    parts = s.split("/")
    return len(parts) == 2 and parts[0] != "" and parts[1] != ""

def helper_valid_sha(sha):
    if type(sha) != "string":
        return False
    s = sha.strip()
    return s != "" and " " not in s and "/" not in s and ".." not in s

def helper_normalize_base_url(raw):
    if type(raw) != "string" or raw.strip() == "":
        return DEFAULT_API_BASE_URL
    return raw.strip().rstrip("/")

def helper_parse_int(val, fallback):
    t = type(val)
    if t == "int":
        return val
    if t == "float":
        return int(val)
    return fallback
