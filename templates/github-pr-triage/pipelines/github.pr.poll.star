pipeline(
    name = "github.pr.poll",
    kind = "command",
    mode = "sync",
    description = "由 cron 定时触发，轮询检查 PR Checks 与审查评论并执行自动分流",
    inputs = {
        "repo": "目标仓库（owner/name）",
        "pr_number": "Pull Request 编号",
        "head_sha": "待检验并锁定的提交 SHA",
        "job_name": "登记的 cron 任务名（分流最终动作成功后自动注销）",
        "api_base_url": "可选 GitHub API Base URL（默认 https://api.github.com）",
        "graphql_url": "可选 GitHub GraphQL URL（默认由 api_base_url 自动推导；/api/v3 映射为 /api/graphql）",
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
PAGE_SIZE = 100
MAX_PAGES = 50

REVIEW_THREADS_QUERY = """query($owner: String!, $name: String!, $number: Int!, $cursor: String) {
  repository(owner: $owner, name: $name) {
    pullRequest(number: $number) {
      reviewThreads(first: 100, after: $cursor) {
        pageInfo {
          hasNextPage
          endCursor
        }
        nodes {
          id
          isResolved
          isOutdated
          path
          line
          comments(first: 10) {
            nodes {
              author {
                login
              }
              body
            }
          }
        }
      }
    }
  }
}"""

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
    raw_graphql_url = inputs.get("graphql_url", "")
    ctx.assert(type(raw_graphql_url) == "string", "graphql_url must be a string")
    if raw_graphql_url.strip() != "":
        ctx.assert(raw_graphql_url.strip().startswith("https://"), "graphql_url must use https://")
    return True

def run(ctx, inputs, env):
    repo = inputs["repo"].strip()
    pr_number = helper_parse_int(inputs["pr_number"], 0)
    pr_str = str(pr_number)
    head_sha = inputs["head_sha"].strip()
    job_name = inputs.get("job_name", "")
    base_url = helper_normalize_base_url(inputs.get("api_base_url", DEFAULT_API_BASE_URL))
    graphql_url = helper_resolve_graphql_url(base_url, inputs.get("graphql_url", ""))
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

    # 1. 分页检查该 head_sha 下全部 Checks 是否已经完成
    check_runs = helper_fetch_check_runs(ctx, env, base_url, repo, head_sha, headers, secret_headers)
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
        if type(cr) != "dict":
            continue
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

    # 2. 拉取 PR 详情，先检查是否已合并或已关闭（幂等重试保护），再查 GraphQL reviewThreads 与 Reviews（分页）
    pr_resp = env.http.request(
        method = "GET",
        url = base_url + "/repos/" + repo + "/pulls/" + pr_str,
        headers = headers,
        secret_headers = secret_headers,
    )
    ctx.assert(pr_resp["status"] == 200, "failed to fetch pull request: HTTP " + str(pr_resp["status"]))
    pr_data = json.decode(pr_resp["body"])
    ctx.assert(type(pr_data) == "dict", "invalid pull request response")

    current_sha = ""
    head_obj = pr_data.get("head")
    if type(head_obj) == "dict":
        raw_sha = head_obj.get("sha", "")
        if type(raw_sha) == "string":
            current_sha = raw_sha.strip()

    if pr_data.get("merged", False) == True:
        merge_sha = pr_data.get("merge_commit_sha", "")
        if head_sha != "" and current_sha != "" and current_sha != head_sha:
            env.notify.send(
                to = notify_to,
                kind = "pr.triage.merged_different_sha",
                payload = {
                    "repo": repo,
                    "pr_number": pr_number,
                    "head_sha": head_sha,
                    "locked_head_sha": head_sha,
                    "current_head_sha": current_sha,
                    "merge_sha": merge_sha,
                    "already_merged": True,
                    "reason": "head_sha_changed",
                },
            )
            helper_unregister_job(env, job_name)
            return {
                "action": "merged_different_sha",
                "already_merged": True,
                "repo": repo,
                "pr_number": pr_number,
                "locked_head_sha": head_sha,
                "current_head_sha": current_sha,
                "merge_sha": merge_sha,
                "reason": "head_sha_changed",
            }
        env.notify.send(
            to = notify_to,
            kind = "pr.triage.merged",
            payload = {
                "repo": repo,
                "pr_number": pr_number,
                "head_sha": head_sha,
                "merge_sha": merge_sha,
                "auto_merged": False,
                "already_merged": True,
            },
        )
        helper_unregister_job(env, job_name)
        return {
            "action": "merged",
            "auto_merged": False,
            "already_merged": True,
            "repo": repo,
            "pr_number": pr_number,
            "head_sha": head_sha,
            "merge_sha": merge_sha,
        }

    pr_state = pr_data.get("state", "open")
    if type(pr_state) == "string" and pr_state != "" and pr_state != "open":
        env.notify.send(
            to = notify_to,
            kind = "pr.triage.closed",
            payload = {
                "repo": repo,
                "pr_number": pr_number,
                "head_sha": head_sha,
                "state": pr_state,
                "pr_title": pr_data.get("title", ""),
                "pr_url": pr_data.get("html_url", ""),
            },
        )
        helper_unregister_job(env, job_name)
        return {
            "action": "closed",
            "state": pr_state,
            "repo": repo,
            "pr_number": pr_number,
            "head_sha": head_sha,
        }

    review_threads = helper_fetch_review_threads(ctx, env, graphql_url, repo, pr_number, secret_headers)
    reviews_list = helper_fetch_paginated_list(
        ctx,
        env,
        base_url + "/repos/" + repo + "/pulls/" + pr_str + "/reviews",
        headers,
        secret_headers,
        "reviews",
    )

    unresolved_comments = helper_collect_unresolved_feedback(review_threads, reviews_list)

    # 3. 路径 (b)：Checks 有失败项或存在未解决审查讨论 -> 一次性打包退回 Bot，成功后再注销轮询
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
        helper_unregister_job(env, job_name)
        return {
            "action": "returned",
            "repo": repo,
            "pr_number": pr_number,
            "head_sha": head_sha,
            "failed_check_count": len(failed_checks),
            "unresolved_comment_count": len(unresolved_comments),
        }

    # 4. 路径 (c)：Checks 全部通过且无未解决讨论，先核对 PR 当前 head_sha 未漂移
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
        helper_unregister_job(env, job_name)
        return {
            "action": "merge_rejected",
            "reason": "head_sha_changed",
            "expected_head_sha": head_sha,
            "actual_head_sha": current_sha,
        }

    # 5. 分页拉取变更文件清单，计算总变更行数与敏感路径命中情况
    files_list = helper_fetch_paginated_list(
        ctx,
        env,
        base_url + "/repos/" + repo + "/pulls/" + pr_str + "/files",
        headers,
        secret_headers,
        "pull request files",
    )

    total_changes = 0
    changed_files = []
    touched_sensitive = []
    for f in files_list:
        if type(f) != "dict":
            continue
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

    # 6. 低风险小改动 -> 直接执行 Merge 并发送回执，全部成功后再注销轮询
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
            if type(merge_data) != "dict":
                merge_data = {}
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
            helper_unregister_job(env, job_name)
            return {
                "action": "merged",
                "auto_merged": True,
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
                    helper_unregister_job(env, job_name)
                    return {
                        "action": "already_merged",
                        "merged": True,
                        "already_merged": True,
                        "auto_merged": False,
                        "repo": repo,
                        "pr_number": pr_number,
                        "head_sha": head_sha,
                        "merge_sha": recheck["merge_sha"],
                    }
                env.notify.send(
                    to = notify_to,
                    kind = "pr.triage.merged_different_sha",
                    payload = {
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
                helper_unregister_job(env, job_name)
                return {
                    "action": "head_changed",
                    "merged": True,
                    "already_merged": True,
                    "reason": "head_changed",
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
                "repo": repo,
                "pr_number": pr_number,
                "head_sha": head_sha,
                "http_status": merge_resp["status"],
                "message": merge_data.get("message", "merge failed"),
            },
        )
        helper_unregister_job(env, job_name)
        return {
            "action": "merge_failed",
            "http_status": merge_resp["status"],
            "message": merge_data.get("message", "merge failed"),
        }

    # 7. 高风险改动或触及敏感路径 -> 同一 (repo, pr_number, head_sha) 只以最新一张工单为唯一权威状态：
    #    - 最新工单为 pending：当前轮次仍在等待审批，不重复建单，注销 cron 并返回 already_requested；
    #    - 最新工单为 approved（且 PR 仍 open、当前 head.sha == locked head_sha，已在步骤 2 与步骤 4 核验）：
    #      不依赖旧审批流进程是否存活，直接在 github.pr.poll 中执行幂等合并并发送回执，再注销 cron；
    #    - 无历史工单，或最新工单为 rejected / 其他终态：忽略所有更早的历史旧工单（即使曾有旧 pending），
    #      允许创建新一轮审批工单并触发 github.pr.approval_merge。
    latest_ticket = helper_find_latest_ticket(env, repo, pr_number, head_sha)
    if latest_ticket != None:
        latest_status = latest_ticket.get("status", "")
        if latest_status == "pending":
            helper_unregister_job(env, job_name)
            return {
                "action": "approval_requested",
                "already_requested": True,
                "ticket_id": latest_ticket.get("id", ""),
                "ticket_status": latest_status,
                "repo": repo,
                "pr_number": pr_number,
                "head_sha": head_sha,
                "reasons": reasons,
                "total_changes": total_changes,
                "touched_sensitive": touched_sensitive,
            }
        if latest_status == "approved":
            approved_id = latest_ticket.get("id", "")
            decided_by = latest_ticket.get("decided_by", "")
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
                        "ticket_id": approved_id,
                        "repo": repo,
                        "pr_number": pr_number,
                        "head_sha": head_sha,
                        "merge_sha": merge_data.get("sha", ""),
                        "auto_merged": False,
                        "approved_by": decided_by,
                        "total_changes": total_changes,
                        "touched_sensitive": touched_sensitive,
                    },
                )
                helper_unregister_job(env, job_name)
                return {
                    "action": "merged",
                    "auto_merged": False,
                    "ticket_id": approved_id,
                    "approved_by": decided_by,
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
                        helper_unregister_job(env, job_name)
                        return {
                            "action": "already_merged",
                            "merged": True,
                            "already_merged": True,
                            "auto_merged": False,
                            "ticket_id": approved_id,
                            "approved_by": decided_by,
                            "repo": repo,
                            "pr_number": pr_number,
                            "head_sha": head_sha,
                            "merge_sha": recheck["merge_sha"],
                        }
                    env.notify.send(
                        to = notify_to,
                        kind = "pr.triage.merged_different_sha",
                        payload = {
                            "ticket_id": approved_id,
                            "approved_by": decided_by,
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
                    helper_unregister_job(env, job_name)
                    return {
                        "action": "head_changed",
                        "merged": True,
                        "already_merged": True,
                        "reason": "head_changed",
                        "ticket_id": approved_id,
                        "approved_by": decided_by,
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
                    "ticket_id": approved_id,
                    "repo": repo,
                    "pr_number": pr_number,
                    "head_sha": head_sha,
                    "approved_by": decided_by,
                    "http_status": merge_resp["status"],
                    "message": merge_data.get("message", "merge failed"),
                },
            )
            helper_unregister_job(env, job_name)
            return {
                "action": "merge_failed",
                "ticket_id": approved_id,
                "approved_by": decided_by,
                "http_status": merge_resp["status"],
                "message": merge_data.get("message", "merge failed"),
            }

    # 转入持久化审批合并流水线，成功触发后再注销轮询。
    # 父流水线的 hbsc1: 令牌绑定 poll 自身，不能拿去通过 approval_merge 的用户门禁。
    # cron 路径显式转发 cron_token；手动路径已在本流水线验过 admin，再经 cron 拉起子流水线，
    # 由 cron runner 注入 cron_token。直接调用 approval_merge 且 manual=true 时仍校验 admin 令牌。
    approval_inputs = {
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
    }
    approval_run_id = ""
    if inputs.get("manual", False):
        approval_job = "github-pr-approval:" + repo + "#" + str(pr_number) + ":" + head_sha
        approval_inputs["pipeline"] = "github.pr.approval_merge"
        approval_inputs["job_name"] = approval_job
        env.cron.register(
            name = approval_job,
            interval = "24h",
            immediate = True,
            payload = approval_inputs,
        )
    else:
        sub = ctx.command("github.pr.approval_merge", approval_inputs, secrets = ["cron_token"])
        approval_run_id = sub.get("run_id", "")
    helper_unregister_job(env, job_name)
    return {
        "action": "approval_requested",
        "approval_run_id": approval_run_id,
        "repo": repo,
        "pr_number": pr_number,
        "head_sha": head_sha,
        "reasons": reasons,
        "total_changes": total_changes,
        "touched_sensitive": touched_sensitive,
    }

def helper_unregister_job(env, job_name):
    if type(job_name) == "string" and job_name.strip() != "":
        env.cron.unregister(name = job_name.strip())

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

def helper_find_latest_ticket(env, repo, pr_number, head_sha):
    listed = env.ticket.list(status = "", approver_role = "")
    if type(listed) != "dict":
        return None
    tickets = listed.get("tickets", [])
    if type(tickets) != "list":
        return None
    latest = None
    latest_created = ""
    for tk in tickets:
        if type(tk) != "dict":
            continue
        snap = tk.get("snapshot")
        if type(snap) != "dict":
            continue
        if snap.get("repo", "") == repo and helper_parse_int(snap.get("pr_number", 0), 0) == pr_number and snap.get("head_sha", "") == head_sha:
            cand_created = tk.get("created_at", "")
            if type(cand_created) != "string":
                cand_created = ""
            if latest == None:
                latest = tk
                latest_created = cand_created
            elif latest_created != "" and cand_created != "":
                if cand_created >= latest_created:
                    latest = tk
                    latest_created = cand_created
            else:
                # ticket.list 按 created_at 升序返回；未提供 created_at 时以列表后者为最新工单
                latest = tk
                latest_created = cand_created
    return latest

def helper_resolve_graphql_url(base_url, explicit_graphql_url):
    if type(explicit_graphql_url) == "string" and explicit_graphql_url.strip() != "":
        return explicit_graphql_url.strip().rstrip("/")
    normalized = helper_normalize_base_url(base_url)
    if normalized.endswith("/api/v3"):
        return normalized[:-len("/api/v3")] + "/api/graphql"
    return normalized + "/graphql"

def helper_fetch_check_runs(ctx, env, base_url, repo, head_sha, headers, secret_headers):
    all_runs = []
    for page in range(1, MAX_PAGES + 1):
        resp = env.http.request(
            method = "GET",
            url = base_url + "/repos/" + repo + "/commits/" + head_sha + "/check-runs?per_page=" + str(PAGE_SIZE) + "&page=" + str(page),
            headers = headers,
            secret_headers = secret_headers,
        )
        ctx.assert(resp["status"] == 200, "failed to fetch check-runs: HTTP " + str(resp["status"]))
        data = json.decode(resp["body"])
        ctx.assert(type(data) == "dict", "invalid check-runs response")
        page_runs = data.get("check_runs", [])
        if type(page_runs) != "list" or len(page_runs) == 0:
            break
        for cr in page_runs:
            all_runs.append(cr)
        total_count = helper_parse_int(data.get("total_count", 0), 0)
        if total_count > 0:
            if len(all_runs) >= total_count:
                break
        elif len(page_runs) < PAGE_SIZE:
            break
    return all_runs

def helper_fetch_paginated_list(ctx, env, url_base, headers, secret_headers, label):
    items = []
    for page in range(1, MAX_PAGES + 1):
        resp = env.http.request(
            method = "GET",
            url = url_base + "?per_page=" + str(PAGE_SIZE) + "&page=" + str(page),
            headers = headers,
            secret_headers = secret_headers,
        )
        ctx.assert(resp["status"] == 200, "failed to fetch " + label + ": HTTP " + str(resp["status"]))
        page_items = json.decode(resp["body"])
        if type(page_items) != "list" or len(page_items) == 0:
            break
        for item in page_items:
            items.append(item)
        if len(page_items) < PAGE_SIZE:
            break
    return items

def helper_fetch_review_threads(ctx, env, graphql_url, repo, pr_number, secret_headers):
    parts = repo.split("/")
    owner = parts[0]
    name = parts[1]
    graphql_headers = {
        "Accept": "application/vnd.github+json",
        "Content-Type": "application/json",
        "User-Agent": "hbots-github-pr-triage",
    }
    threads = []
    cursor = None
    for _ in range(MAX_PAGES):
        variables = {
            "owner": owner,
            "name": name,
            "number": pr_number,
        }
        if cursor != None:
            variables["cursor"] = cursor
        resp = env.http.request(
            method = "POST",
            url = graphql_url,
            headers = graphql_headers,
            secret_headers = secret_headers,
            body = {
                "query": REVIEW_THREADS_QUERY,
                "variables": variables,
            },
        )
        ctx.assert(resp["status"] == 200, "failed to fetch review threads via GraphQL: HTTP " + str(resp["status"]))
        payload = json.decode(resp["body"])
        ctx.assert(type(payload) == "dict", "invalid GraphQL response")
        errs = payload.get("errors")
        ctx.assert(errs == None or (type(errs) == "list" and len(errs) == 0), "GraphQL query returned errors")
        data_obj = payload.get("data")
        repo_obj = data_obj.get("repository") if type(data_obj) == "dict" else None
        pr_obj = repo_obj.get("pullRequest") if type(repo_obj) == "dict" else None
        rt_obj = pr_obj.get("reviewThreads") if type(pr_obj) == "dict" else None
        ctx.assert(type(rt_obj) == "dict", "GraphQL response missing pullRequest.reviewThreads")
        nodes = rt_obj.get("nodes", [])
        if type(nodes) == "list":
            for node in nodes:
                if type(node) == "dict":
                    threads.append(node)
        page_info = rt_obj.get("pageInfo")
        if type(page_info) == "dict" and page_info.get("hasNextPage", False) == True:
            next_cursor = page_info.get("endCursor", "")
            if type(next_cursor) == "string" and next_cursor != "" and next_cursor != cursor:
                cursor = next_cursor
                continue
        break
    return threads

def helper_collect_unresolved_feedback(review_threads, reviews_list):
    unresolved = []
    if type(review_threads) == "list":
        for t in review_threads:
            if type(t) != "dict":
                continue
            if t.get("isResolved", False) == True:
                continue
            comments_conn = t.get("comments")
            comment_nodes = []
            if type(comments_conn) == "dict":
                cn = comments_conn.get("nodes")
                if type(cn) == "list":
                    comment_nodes = cn
            first_author = ""
            first_body = ""
            comment_items = []
            for cn in comment_nodes:
                if type(cn) != "dict":
                    continue
                author_obj = cn.get("author")
                author = ""
                if type(author_obj) == "dict":
                    author = author_obj.get("login", "")
                body = cn.get("body", "")
                if first_author == "" and author != "":
                    first_author = author
                if first_body == "" and body != "":
                    first_body = body
                if body != "":
                    comment_items.append({
                        "author": author,
                        "body": body,
                    })
            unresolved.append({
                "source": "review_thread",
                "id": t.get("id", ""),
                "path": t.get("path", ""),
                "line": t.get("line", 0),
                "outdated": t.get("isOutdated", False),
                "author": first_author,
                "body": first_body,
                "comments": comment_items,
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
    return raw.strip().rstrip("/")

def helper_parse_int(val, fallback):
    t = type(val)
    if t == "int":
        return val
    if t == "float":
        return int(val)
    return fallback
