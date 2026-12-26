"""核验组织主分支新增提交对应的 PR、审查应用和工作流。"""

import json
import subprocess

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


def api(repo, path, *, pages=False):
    extra = ["--paginate", "--slurp"] if pages else []
    raw = subprocess.check_output(
        ["gh", "api", "--hostname", "github.com", f"repos/{repo}/{path}".rstrip("/"), *extra], timeout=120
    )
    result = json.loads(raw)
    return [row for page in result for row in page] if pages else result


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
    runs = api(SOURCE, f"actions/runs?event=pull_request&head_sha={head}&per_page=100")
    require(runs["total_count"] == len(runs["workflow_runs"]), "组织工作流记录不完整")
    latest = {}
    for r in runs["workflow_runs"]:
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
    result = api(SOURCE, f"commits/{head}/check-runs?filter=latest&per_page=100")
    require(result["total_count"] == len(result["check_runs"]), "检查记录不完整")
    check_review(pr, result["check_runs"])
    print(f"组织 PR #{pr['number']} 已通过核验，候选 {head}，合并提交 {sha}")
