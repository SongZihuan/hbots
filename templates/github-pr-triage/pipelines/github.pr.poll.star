pipeline(
    name = "github.pr.poll",
    kind = "command",
    mode = "sync",
    description = "由 cron 定时触发，轮询检查 PR Checks 与审查评论并执行自动分流",
    inputs = {
        "repo": "目标仓库（owner/name）",
        "pr_number": "Pull Request 编号",
        "head_sha": "待检验并锁定的提交 SHA",
        "job_name": "登记的 cron 任务名（检查结束后自动注销）",
        "api_base_url": "可选 GitHub API Base URL（默认 https://api.github.com）",
        "max_auto_merge_lines": "可选自动合并变更行数上限（默认 200）",
        "sensitive_paths": "可选敏感路径前缀列表",
        "merge_method": "可选合并方式（默认 squash）",
        "approval_timeout": "可选审批超时（默认 24h）",
        "approver_role": "可选审批角色（默认 admin）",
        "notify_to": "回执通知目标",
        "submitted_by": "提交者标识",
        "manual": "可选，管理员手动触发时设为 true",
    },
)

DEFAULT_API_BASE_URL = "https://api.github.com"
DEFAULT_MAX_AUTO_MERGE_LINES = 200
DEFAULT_SENSITIVE_PATHS = [".github/", "auth/", "secret/", "security/", "infra/"]
DEFAULT_MERGE_METHOD = "squash"
DEFAULT_APPROVAL_TIMEOUT = "24h"
DEFAULT_APPROVER_ROLE = "admin"
PASSING_CONCLUSIONS = ["success", "neutral", "skipped"]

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
    repo = inputs["repo"].strip()
    pr_number = helper_parse_int(inputs["pr_number"], 0)
    pr_str = str(pr_number)
    head_sha = inputs["head_sha"].strip()
    job_name = inputs.get("job_name", "")
    base_url = helper_normalize_base_url(inputs.get("api_base_url", DEFAULT_API_BASE_URL))
    max_lines = helper_parse_int(inputs.get("max_auto_merge_lines", DEFAULT_MAX_AUTO_MERGE_LINES), DEFAULT_MAX_AUTO_MERGE_LINES)
    sensitive_paths = inputs.get("sensitive_paths", DEFAULT_SENSITIVE_PATHS)
    merge_method = inputs.get("merge_method", DEFAULT_MERGE_METHOD)
    approval_timeout = inputs.get("approval_timeout", DEFAULT_APPROVAL_TIMEOUT)
    approver_role = inputs.get("approver_role", DEFAULT_APPROVER_ROLE)
    notify_to = inputs.get("notify_to", "")
    submitted_by = inputs.get("submitted_by", "")
    if notify_to == "" and submitted_by != "":
        notify_to = "user:" + submitted_by
    if notify_to == "":
        notify_to = "role:" + approver_role

    headers = {
        "Accept": "application/vnd.github+json",
        "User-Agent": "hbots-github-pr-triage",
    }
    secret_headers = {
        "Authorization": ctx.secret_format("Bearer {}", ctx.secret("secret", "github_token")),
    }

    # 1. 检查该 head_sha 下全部 Checks 是否已经完成
    checks_resp = env.http.request(
        method = "GET",
        url = base_url + "/repos/" + repo + "/commits/" + head_sha + "/check-runs",
        headers = headers,
        secret_headers = secret_headers,
    )
    ctx.assert(checks_resp["status"] == 200, "failed to fetch check-runs: HTTP " + str(checks_resp["status"]))
    checks_data = json.decode(checks_resp["body"])
    check_runs = checks_data.get("check_runs", [])
    if len(check_runs) == 0:
        return {
            "state": "pending",
            "reason": "no_check_runs_yet",
            "repo": repo,
            "pr_number": pr_number,
            "head_sha": head_sha,
        }

    pending_checks = []
    failed_checks = []
    for cr in check_runs:
        name = cr.get("name", "unknown")
        status = cr.get("status", "")
        if status != "completed":
            pending_checks.append(name)
            continue
        conclusion = cr.get("conclusion", "")
        if conclusion not in PASSING_CONCLUSIONS:
            output_obj = cr.get("output")
            summary = ""
            if type(output_obj) == "dict":
                summary = output_obj.get("summary", "") or output_obj.get("title", "")
            failed_checks.append({
                "name": name,
                "status": status,
                "conclusion": conclusion,
                "details_url": cr.get("details_url", "") or cr.get("html_url", ""),
                "summary": summary,
            })

    if len(pending_checks) > 0:
        return {
            "state": "pending",
            "repo": repo,
            "pr_number": pr_number,
            "head_sha": head_sha,
            "pending_checks": pending_checks,
        }

    # 2. 全部 Checks 已结束，先注销 cron 轮询任务，防止重复触发分流
    if type(job_name) == "string" and job_name.strip() != "":
        env.cron.unregister(name = job_name.strip())

    # 3. 拉取 PR 详情、行级审查评论与 Review 状态
    pr_resp = env.http.request(
        method = "GET",
        url = base_url + "/repos/" + repo + "/pulls/" + pr_str,
        headers = headers,
        secret_headers = secret_headers,
    )
    ctx.assert(pr_resp["status"] == 200, "failed to fetch pull request: HTTP " + str(pr_resp["status"]))
    pr_data = json.decode(pr_resp["body"])

    comments_resp = env.http.request(
        method = "GET",
        url = base_url + "/repos/" + repo + "/pulls/" + pr_str + "/comments",
        headers = headers,
        secret_headers = secret_headers,
    )
    ctx.assert(comments_resp["status"] == 200, "failed to fetch review comments: HTTP " + str(comments_resp["status"]))
    comments_list = json.decode(comments_resp["body"])

    reviews_resp = env.http.request(
        method = "GET",
        url = base_url + "/repos/" + repo + "/pulls/" + pr_str + "/reviews",
        headers = headers,
        secret_headers = secret_headers,
    )
    ctx.assert(reviews_resp["status"] == 200, "failed to fetch reviews: HTTP " + str(reviews_resp["status"]))
    reviews_list = json.decode(reviews_resp["body"])

    unresolved_comments = helper_collect_unresolved_feedback(comments_list, reviews_list)

    # 4. 路径 (b)：Checks 有失败项或存在未解决审查评论 -> 一次性打包退回 Bot
    if len(failed_checks) > 0 or len(unresolved_comments) > 0:
        payload = {
            "repo": repo,
            "pr_number": pr_number,
            "head_sha": head_sha,
            "pr_title": pr_data.get("title", ""),
            "pr_url": pr_data.get("html_url", ""),
            "failed_checks": failed_checks,
            "unresolved_comments": unresolved_comments,
            "failed_check_count": len(failed_checks),
            "unresolved_comment_count": len(unresolved_comments),
        }
        env.notify.send(
            to = notify_to,
            kind = "pr.triage.returned",
            payload = payload,
        )
        return {
            "action": "returned",
            "repo": repo,
            "pr_number": pr_number,
            "head_sha": head_sha,
            "failed_check_count": len(failed_checks),
            "unresolved_comment_count": len(unresolved_comments),
        }

    # 5. 路径 (c)：Checks 全部通过且无未解决评论，先核对 PR 当前 head_sha 未漂移
    current_sha = ""
    head_obj = pr_data.get("head")
    if type(head_obj) == "dict":
        current_sha = head_obj.get("sha", "")
    if current_sha != head_sha:
        reject_payload = {
            "repo": repo,
            "pr_number": pr_number,
            "expected_head_sha": head_sha,
            "actual_head_sha": current_sha,
            "reason": "head_sha_changed",
            "error": "PR head_sha changed before triage merge; refusing action",
        }
        env.notify.send(
            to = notify_to,
            kind = "pr.triage.merge_rejected",
            payload = reject_payload,
        )
        return {
            "action": "merge_rejected",
            "reason": "head_sha_changed",
            "expected_head_sha": head_sha,
            "actual_head_sha": current_sha,
        }

    # 6. 拉取变更文件清单，计算总变更行数与敏感路径命中情况
    files_resp = env.http.request(
        method = "GET",
        url = base_url + "/repos/" + repo + "/pulls/" + pr_str + "/files",
        headers = headers,
        secret_headers = secret_headers,
    )
    ctx.assert(files_resp["status"] == 200, "failed to fetch pull request files: HTTP " + str(files_resp["status"]))
    files_list = json.decode(files_resp["body"])

    total_changes = 0
    changed_files = []
    touched_sensitive = []
    for f in files_list:
        fname = f.get("filename", "")
        if fname != "":
            changed_files.append(fname)
            if helper_matches_sensitive(fname, sensitive_paths):
                touched_sensitive.append(fname)
        if f.get("changes") != None:
            total_changes += helper_parse_int(f.get("changes"), 0)
        else:
            total_changes += helper_parse_int(f.get("additions"), 0) + helper_parse_int(f.get("deletions"), 0)

    if len(files_list) == 0:
        total_changes = helper_parse_int(pr_data.get("additions"), 0) + helper_parse_int(pr_data.get("deletions"), 0)

    reasons = []
    if total_changes > max_lines:
        reasons.append("diff_exceeds_threshold")
    if len(touched_sensitive) > 0:
        reasons.append("sensitive_path_touched")

    # 7. 低风险小改动 -> 直接执行 Merge 并发送回执
    if len(reasons) == 0:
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
        if merge_resp["status"] == 200 and merge_data.get("merged", False) == True:
            env.notify.send(
                to = notify_to,
                kind = "pr.triage.merged",
                payload = {
                    "repo": repo,
                    "pr_number": pr_number,
                    "head_sha": head_sha,
                    "merge_sha": merge_data.get("sha", ""),
                    "auto_merged": True,
                    "total_changes": total_changes,
                    "changed_files": changed_files,
                },
            )
            return {
                "action": "merged",
                "auto_merged": True,
                "repo": repo,
                "pr_number": pr_number,
                "head_sha": head_sha,
                "merge_sha": merge_data.get("sha", ""),
            }
        env.notify.send(
            to = notify_to,
            kind = "pr.triage.merge_failed",
            payload = {
                "repo": repo,
                "pr_number": pr_number,
                "head_sha": head_sha,
                "http_status": merge_resp["status"],
                "message": merge_data.get("message", "merge failed"),
            },
        )
        return {
            "action": "merge_failed",
            "http_status": merge_resp["status"],
            "message": merge_data.get("message", "merge failed"),
        }

    # 8. 高风险改动或触及敏感路径 -> 转入持久化审批合并流水线
    sub = ctx.command("github.pr.approval_merge", {
        "repo": repo,
        "pr_number": pr_number,
        "head_sha": head_sha,
        "pr_title": pr_data.get("title", ""),
        "pr_url": pr_data.get("html_url", ""),
        "api_base_url": base_url,
        "merge_method": merge_method,
        "approval_timeout": approval_timeout,
        "approver_role": approver_role,
        "notify_to": notify_to,
        "submitted_by": submitted_by,
        "total_changes": total_changes,
        "max_auto_merge_lines": max_lines,
        "changed_files": changed_files,
        "touched_sensitive": touched_sensitive,
        "reasons": reasons,
        "manual": inputs.get("manual", False),
    })
    return {
        "action": "approval_requested",
        "approval_run_id": sub.get("run_id", ""),
        "repo": repo,
        "pr_number": pr_number,
        "head_sha": head_sha,
        "reasons": reasons,
        "total_changes": total_changes,
        "touched_sensitive": touched_sensitive,
    }

def helper_collect_unresolved_feedback(comments_list, reviews_list):
    unresolved = []
    if type(comments_list) == "list":
        for c in comments_list:
            if type(c) != "dict":
                continue
            if c.get("resolved", False) == True:
                continue
            user = c.get("user")
            author = ""
            if type(user) == "dict":
                author = user.get("login", "")
            unresolved.append({
                "source": "review_comment",
                "id": c.get("id", 0),
                "path": c.get("path", ""),
                "line": c.get("line", c.get("original_line", 0)),
                "author": author,
                "body": c.get("body", ""),
                "url": c.get("html_url", ""),
            })
    if type(reviews_list) == "list":
        latest_by_reviewer = {}
        reviewer_order = []
        for rev in reviews_list:
            if type(rev) != "dict":
                continue
            state = rev.get("state", "")
            if state not in ["CHANGES_REQUESTED", "APPROVED", "DISMISSED"]:
                continue
            user = rev.get("user")
            author = "reviewer"
            if type(user) == "dict" and user.get("login", "") != "":
                author = user.get("login", "")
            if author not in latest_by_reviewer:
                reviewer_order.append(author)
            latest_by_reviewer[author] = rev
        for author in reviewer_order:
            rev = latest_by_reviewer[author]
            if rev.get("state", "") == "CHANGES_REQUESTED":
                unresolved.append({
                    "source": "review",
                    "id": rev.get("id", 0),
                    "author": author,
                    "state": "CHANGES_REQUESTED",
                    "body": rev.get("body", ""),
                    "url": rev.get("html_url", ""),
                })
    return unresolved

def helper_matches_sensitive(filename, prefixes):
    if type(prefixes) != "list":
        return False
    for prefix in prefixes:
        if type(prefix) != "string":
            continue
        p = prefix.strip()
        if p == "":
            continue
        if p.endswith("/"):
            if filename.startswith(p):
                return True
        elif filename == p or filename.startswith(p + "/") or filename.startswith(p):
            return True
    return False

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
    s = raw.strip()
    if s.endswith("/"):
        s = s[:-1]
    return s

def helper_parse_int(val, fallback):
    t = type(val)
    if t == "int":
        return val
    if t == "float":
        return int(val)
    return fallback
