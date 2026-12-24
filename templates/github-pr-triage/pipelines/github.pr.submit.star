pipeline(
    name = "github.pr.submit",
    kind = "command",
    mode = "sync",
    description = "接收 Bot 提交的 GitHub PR 交付请求并登记 cron 轮询分流",
    inputs = {
        "repo": "目标仓库（owner/name）",
        "pr_number": "Pull Request 编号（正整数）",
        "head_sha": "待检验并锁定的提交 SHA",
        "api_base_url": "可选 GitHub API Base URL（默认 https://api.github.com）",
        "graphql_url": "可选 GitHub GraphQL URL（默认由 api_base_url 自动推导；/api/v3 映射为 /api/graphql）",
        "max_auto_merge_lines": "可选低风险自动合并变更行数上限（默认 200）",
        "sensitive_paths": "可选敏感路径前缀列表（默认 [\".github/\", \"auth/\", \"secret/\", \"security/\", \"infra/\"]）",
        "poll_interval": "可选 cron 轮询间隔（默认 30s）",
        "merge_method": "可选合并方式（squash/merge/rebase，默认 squash）",
        "approval_timeout": "可选人工审批等待超时（默认 24h）",
        "approver_role": "可选高风险审批角色（默认 admin）",
        "notify_to": "可选回执通知目标（默认投递给提交者本人）",
    },
)

DEFAULT_API_BASE_URL = "https://api.github.com"
DEFAULT_MAX_AUTO_MERGE_LINES = 200
DEFAULT_SENSITIVE_PATHS = [".github/", "auth/", "secret/", "security/", "infra/"]
DEFAULT_POLL_INTERVAL = "30s"
DEFAULT_MERGE_METHOD = "squash"
DEFAULT_APPROVAL_TIMEOUT = "24h"
DEFAULT_APPROVER_ROLE = "admin"

def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"), allowed = ["role:bot", "role:admin"])
    repo = inputs.get("repo", "")
    ctx.assert(helper_valid_repo(repo), "repo must be formatted as owner/name")
    pr_number = helper_parse_int(inputs.get("pr_number", 0), 0)
    ctx.assert(pr_number > 0, "pr_number must be a positive integer")
    head_sha = inputs.get("head_sha", "")
    ctx.assert(helper_valid_sha(head_sha), "head_sha is required")
    base_url = helper_normalize_base_url(inputs.get("api_base_url", DEFAULT_API_BASE_URL))
    ctx.assert(base_url.startswith("https://"), "api_base_url must use https://")
    raw_graphql_url = inputs.get("graphql_url", "")
    ctx.assert(type(raw_graphql_url) == "string", "graphql_url must be a string")
    if raw_graphql_url.strip() != "":
        ctx.assert(raw_graphql_url.strip().startswith("https://"), "graphql_url must use https://")
    max_lines = helper_parse_int(inputs.get("max_auto_merge_lines", DEFAULT_MAX_AUTO_MERGE_LINES), -1)
    ctx.assert(max_lines >= 0, "max_auto_merge_lines must be >= 0")
    merge_method = inputs.get("merge_method", DEFAULT_MERGE_METHOD)
    ctx.assert(merge_method in ["merge", "squash", "rebase"], "merge_method must be merge, squash, or rebase")
    sensitive = inputs.get("sensitive_paths", DEFAULT_SENSITIVE_PATHS)
    ctx.assert(type(sensitive) == "list", "sensitive_paths must be a list of path prefixes")
    for p in sensitive:
        ctx.assert(type(p) == "string" and p.strip() != "", "sensitive_paths entries must be non-empty strings")
    return True

def run(ctx, inputs, env):
    repo = inputs["repo"].strip()
    pr_number = helper_parse_int(inputs["pr_number"], 0)
    head_sha = inputs["head_sha"].strip()
    base_url = helper_normalize_base_url(inputs.get("api_base_url", DEFAULT_API_BASE_URL))
    graphql_url = inputs.get("graphql_url", "").strip().rstrip("/")
    max_lines = helper_parse_int(inputs.get("max_auto_merge_lines", DEFAULT_MAX_AUTO_MERGE_LINES), DEFAULT_MAX_AUTO_MERGE_LINES)
    sensitive_paths = inputs.get("sensitive_paths", DEFAULT_SENSITIVE_PATHS)
    poll_interval = inputs.get("poll_interval", DEFAULT_POLL_INTERVAL)
    if type(poll_interval) != "string" or poll_interval.strip() == "":
        poll_interval = DEFAULT_POLL_INTERVAL
    merge_method = inputs.get("merge_method", DEFAULT_MERGE_METHOD)
    approval_timeout = inputs.get("approval_timeout", DEFAULT_APPROVAL_TIMEOUT)
    if type(approval_timeout) != "string" or approval_timeout.strip() == "":
        approval_timeout = DEFAULT_APPROVAL_TIMEOUT
    approver_role = inputs.get("approver_role", DEFAULT_APPROVER_ROLE)
    if type(approver_role) != "string" or approver_role.strip() == "":
        approver_role = DEFAULT_APPROVER_ROLE

    actor_id = ctx.var("runner", "actor_id")
    notify_to = inputs.get("notify_to", "")
    if type(notify_to) != "string" or notify_to.strip() == "":
        notify_to = "user:" + actor_id
    else:
        notify_to = notify_to.strip()

    job_name = "github-pr-triage:" + repo + "#" + str(pr_number) + ":" + head_sha
    env.cron.register(
        name = job_name,
        interval = poll_interval,
        immediate = True,
        payload = {
            "pipeline": "github.pr.poll",
            "job_name": job_name,
            "repo": repo,
            "pr_number": pr_number,
            "head_sha": head_sha,
            "api_base_url": base_url,
            "graphql_url": graphql_url,
            "max_auto_merge_lines": max_lines,
            "sensitive_paths": sensitive_paths,
            "merge_method": merge_method,
            "approval_timeout": approval_timeout,
            "approver_role": approver_role,
            "notify_to": notify_to,
            "submitted_by": actor_id,
        },
    )
    return {
        "accepted": True,
        "job_name": job_name,
        "repo": repo,
        "pr_number": pr_number,
        "head_sha": head_sha,
        "poll_interval": poll_interval,
        "notify_to": notify_to,
    }

def helper_valid_repo(repo):
    if type(repo) != "string":
        return False
    s = repo.strip()
    if s == "" or " " in s or ".." in s or "://" in s:
        return False
    parts = s.split("/")
    if len(parts) != 2:
        return False
    return parts[0] != "" and parts[1] != ""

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
