"""核验组织合并记录和个人主分支快进前的审查。"""

import json
import subprocess
import time

from mirror_assets import DEST, SOURCE

APP = 6141786
ACTIONS = 15368
REQUIRED = {
    ".github/workflows/backend-ci.yml": {"test", "frontend", "shell", "golangci-lint", "release-helpers"},
    ".github/workflows/security-scan.yml": {"backend-security", "frontend-security"},
}
IDS = {SOURCE: 1503367311, DEST: 1305003794}


def require(ok, message):
    if not ok:
        raise RuntimeError(message)


def git(*args):
    return subprocess.check_output(["git", "--no-replace-objects", *args], text=True, timeout=600).strip()


def api(repo, path, *, pages=False, payload=None):
    extra = ["--paginate", "--slurp"] if pages else []
    body = None
    if payload is not None:
        require(repo == DEST and path == "pulls" and not pages, "只允许创建个人审查 PR")
        extra = ["--method", "POST", "--input", "-"]
        body = json.dumps(payload).encode()
    raw = subprocess.check_output(
        ["gh", "api", "--hostname", "github.com", f"repos/{repo}/{path}".rstrip("/"), *extra],
        input=body, timeout=120,
    )
    result = json.loads(raw)
    return [row for page in result for row in page] if pages else result


def paged_records(path, field, *, repo=SOURCE):
    """GitHub 检查与工作流接口将分页记录放在带总数的对象中。"""
    limit = 100
    url = f"{path}&per_page={limit}"
    records = []
    ids = set()
    total = None
    page = 1
    while True:
        response = api(repo, url if page == 1 else f"{url}&page={page}")
        require(isinstance(response, dict), f"{field} 分页响应格式错误")
        count = response.get("total_count")
        require(type(count) is int and count >= 0, f"{field} 总数无效")
        if total is None:
            total = count
        require(total == count, f"{field} 分页期间总数变化")
        batch = response.get(field)
        require(isinstance(batch, list) and len(batch) == min(limit, total - len(records)),
                f"{field} 第 {page} 页记录不完整")
        for record in batch:
            rid = record.get("id") if isinstance(record, dict) else None
            require(type(rid) is int and rid > 0 and rid not in ids, f"{field} 编号无效或重复")
            ids.add(rid)
        records.extend(batch)
        if len(records) == total:
            return records
        page += 1


def check_review(pr, checks):
    """只采用该组织 PR 候选上的指定 App 和本仓 Actions 检查。"""
    head = pr["head"]["sha"]
    current = [c for c in checks if c["head_sha"] == head and (c["started_at"] or pr["created_at"]) >= pr["created_at"]]
    review = [c for c in current if c["name"] == "PR Agent - Review" and c["app"]["id"] == APP]
    require(len(review) == 1 and review[0]["conclusion"] in ("success", "neutral")
            and review[0]["status"] == "completed", "缺少有效的组织 PR Agent 审查")
    require(all(c["status"] == "completed" and c["conclusion"] in ("neutral", "success", "skipped")
                for c in current), "组织 PR 仍有失败或等待中的检查")
    # 验证工作流路径、事件和检查套件。跨仓运行的 pull_requests 可能为空。
    runs = paged_records(f"actions/runs?event=pull_request&head_sha={head}", "workflow_runs")
    latest = {}
    for r in runs:
        if (r["head_sha"] != head or r["head_branch"] != pr["head"]["ref"]
                or r["event"] != "pull_request" or r["repository"]["id"] != IDS[SOURCE]
                or (r.get("head_repository") or {}).get("id") != IDS[DEST]
                or r["created_at"] < pr["created_at"]):
            continue
        if r["pull_requests"]:
            if not any(p["number"] == pr["number"] for p in r["pull_requests"]):
                continue
        elif r["display_title"] != pr["title"]:
            continue
        if r["id"] > latest.get(r["path"], {}).get("id", -1):
            latest[r["path"]] = r
    for path, jobs in REQUIRED.items():
        run = latest.get(path)
        require(run and run["conclusion"] == "success" and run["status"] == "completed",
                f"组织工作流未通过 {path}")
        passed = {c["name"] for c in current if c["app"]["id"] == ACTIONS and
                  c["check_suite"]["id"] == run["check_suite_id"] and c["conclusion"] == "success"}
        require(jobs <= passed, f"缺少成功作业 {sorted(jobs - passed)}")


def check_merge(sha):
    linked = api(SOURCE, f"commits/{sha}/pulls?per_page=100", pages=True)
    matches = [p for p in linked if p["merged_at"] and p["merge_commit_sha"] == sha
               and p["base"]["ref"] == "main" and p["base"]["repo"]["id"] == IDS[SOURCE]
               and (p["head"].get("repo") or {}).get("id") == IDS[DEST]]
    require(len(matches) == 1, "组织 main 没有唯一的已合并个人来源 PR")
    pr = matches[0]
    head = pr["head"]["sha"]
    checks = paged_records(f"commits/{head}/check-runs?filter=latest", "check_runs")
    check_review(pr, checks)
    print(f"组织 PR #{pr['number']} 已通过核验，候选 {head}，合并提交 {sha}")


def _check_personal_pr(pr, current, target):
    require(pr["state"] == "open" and pr["draft"] is False, "个人审查 PR 已关闭或转为草稿")
    for side, repo, sha in (("base", DEST, current), ("head", SOURCE, target)):
        ref = pr[side]
        require((ref.get("repo") or {}).get("id") == IDS[repo] and ref["ref"] == "main"
                and ref["sha"] == sha, f"个人审查 PR 的 {side} 仓库、分支或提交不符")


def ensure_personal_review(current, target):
    """只创建或复用组织 main 到个人 main 的审查 PR，不批准、不合并。"""
    head = SOURCE.split("/")[0] + ":main"
    history = api(DEST, f"pulls?base=main&head={head}&state=all&per_page=100", pages=True)
    active = [p for p in history if p["state"] == "open"]
    require(len(active) <= 1, "个人审查 PR 不唯一")
    if active:
        pr = active[0]
    else:
        require(all(p["head"]["sha"] != target for p in history), "该提交的个人审查 PR 已关闭，不自动重开")
        pr = api(DEST, "pulls", payload={
            "base": "main", "head": head, "maintainer_can_modify": False,
            "title": "同步 shiyi-work/main 到个人主分支",
            "body": "请审查组织主分支。检查通过后由镜像任务快进个人 main，请勿手动合并。",
        })
    _check_personal_pr(pr, current, target)
    number = pr["number"]
    require(type(number) is int and number > 0, "个人审查 PR 编号无效")
    print(f"等待个人审查 PR #{number}，目标提交 {target}", flush=True)
    for attempt in range(10):
        if attempt:
            time.sleep(10)
        checks = paged_records(f"commits/{target}/check-runs?filter=latest", "check_runs", repo=DEST)
        latest = api(DEST, f"pulls/{number}")
        _check_personal_pr(latest, current, target)
        require(latest["number"] == number, "个人审查 PR 编号不符")
        # 跨仓 PR 的 check_run.pull_requests 可能为空，须锁定提交和审查时间。
        reviews = [c for c in checks if c["name"] == "PR Agent - Review" and c["app"]["id"] == APP
                   and c["head_sha"] == target]
        require(len(reviews) <= 1, "个人 PR Agent 检查不唯一")
        if reviews and reviews[0]["status"] == "completed":
            review = reviews[0]
            require((review["started_at"] or "") >= latest["created_at"] and
                    (not review["pull_requests"] or any(p["number"] == number for p in review["pull_requests"])),
                    "个人 PR Agent 审查与当前 PR 不符")
            require(review["conclusion"] in ("success", "neutral"), "个人 PR Agent 审查未通过")
            if latest["mergeable_state"] == "clean":
                print(f"个人审查 PR #{number} 已通过核验")
                return
    raise RuntimeError(f"个人审查 PR #{number} 未就绪，等待下轮核验")
