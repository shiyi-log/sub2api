"""从组织主分支同步到个人仓库。定时发出审查信号，满足检查后只做普通快进。"""

import json
import os
import subprocess
from pathlib import Path
from typing import Any

PERSONAL = "shiyi-log/sub2api"
UPSTREAM = "shiyi-work/sub2api"
SOURCE = f"https://github.com/{UPSTREAM}.git"
BRANCH = "refs/heads/main"
REVIEW_APP = 6141786
REVIEW_NAME = "PR Agent - Review"
ACTIONS_APP = 15368
# 两个不带路径筛选的工作流每次 PR 都必须执行，等待批准时可能还没有任何检查记录。
CI_JOBS = {
    ".github/workflows/backend-ci.yml": {"shell", "frontend", "golangci-lint", "test", "release-helpers"},
    ".github/workflows/security-scan.yml": {"frontend-security", "backend-security"},
}
REQUIRED_CI = set().union(*CI_JOBS.values())


def run(*args: str) -> str:
    return subprocess.check_output(args, text=True, timeout=90).strip()


def api(path: str, *args: str) -> Any:
    return json.loads(run("gh", "api", f"repos/{PERSONAL}/{path}", *args))


def sync_request(target: str) -> dict[str, Any] | None:
    """只复用来自组织 main 的请求。人工关闭同一提交后不自动重开。"""
    pages = api("pulls?base=main&head=shiyi-work:main&state=all&per_page=100", "--paginate", "--slurp")
    closed = None
    for page in pages:
        for pr in page:
            head = pr["head"]
            if (head.get("repo") or {}).get("full_name") != UPSTREAM or head["ref"] != "main":
                continue
            if pr["state"] == "open":
                return pr
            if head["sha"] == target:
                closed = pr
    return closed


def ci_suites(target: str, pr: dict) -> dict[str, int]:
    """将必需的作业绑定到本次跨仓 PR 的最新工作流运行。"""
    pages = api(f"actions/runs?event=pull_request&head_sha={target}&per_page=100", "--paginate", "--slurp")
    runs = [item for page in pages for item in page["workflow_runs"]]
    if any(page["total_count"] != len(runs) for page in pages) or len({r["id"] for r in runs}) != len(runs):
        return {}
    latest = {}
    for item in runs:
        path = item["path"]
        if (
            path not in CI_JOBS
            or item["event"] != "pull_request"
            or item["repository"]["full_name"] != PERSONAL
            or (item.get("head_repository") or {}).get("full_name") != UPSTREAM
            or item["head_branch"] != "main"
            or item["head_sha"] != target
            or item["created_at"] < pr["created_at"]
        ):
            continue
        # 跨仓运行的 pull_requests 可能为空，此时按来源、创建时间和请求标题共同核对。
        if item["pull_requests"]:
            if not any(p["number"] == pr["number"] for p in item["pull_requests"]):
                continue
        elif item["display_title"] != pr["title"]:
            continue
        if path not in latest or item["id"] > latest[path]["id"]:
            latest[path] = item
    if latest.keys() != CI_JOBS.keys() or any(
        r["status"] != "completed" or r["conclusion"] != "success" for r in latest.values()
    ):
        return {}
    return {job: latest[path]["check_suite_id"] for path, jobs in CI_JOBS.items() for job in jobs}


def reviewed(target: str, pr: dict) -> bool:
    """要求目标提交上存在指定 App 的完整检查，不能用其他来源的同名结果替代。"""
    suites = ci_suites(target, pr)
    if not suites:
        return False
    pages = api(f"commits/{target}/check-runs?filter=latest&per_page=100", "--paginate", "--slurp")
    checks = [check for page in pages for check in page["check_runs"]]
    # 分页期间检查可能重跑或新增。缺页和重复记录均需下一轮重读。
    if any(page["total_count"] != len(checks) for page in pages) or len({c["id"] for c in checks}) != len(
        checks
    ):
        print("分页检查结果发生变化，暂不更新。")
        return False
    found = False
    passed = set()
    for check in checks:
        if check["head_sha"] != target or check["status"] != "completed":
            return False
        if check["name"] == REVIEW_NAME and check["app"]["id"] == REVIEW_APP:
            # 个人仓库的审查 App 以 neutral 发布建议。缺失、跳过和失败均不能快进。
            if check["conclusion"] not in ("success", "neutral"):
                return False
            found = True
        elif check["app"]["id"] == ACTIONS_APP and check["name"] in REQUIRED_CI:
            if check["conclusion"] != "success":
                return False
            if check["check_suite"]["id"] == suites[check["name"]]:
                passed.add(check["name"])
        elif check["conclusion"] not in ("success", "neutral", "skipped"):
            return False
    return found and passed == REQUIRED_CI


def remote_tip(remote: str) -> str:
    return run("git", "ls-remote", "--exit-code", "--refs", remote, BRANCH).split()[0]


def sync() -> None:
    if os.environ.get("GITHUB_REPOSITORY") != PERSONAL or os.environ.get("GITHUB_REF") != BRANCH:
        raise SystemExit("只允许从个人仓库的 main 运行")

    current = run("git", "rev-parse", "HEAD")
    run("git", "fetch", "--no-tags", SOURCE, BRANCH)
    target = run("git", "rev-parse", "FETCH_HEAD")
    print(f"shiyi-log/main={current}\nshiyi-work/main={target}", flush=True)
    common = run("git", "merge-base", current, target)
    if common == target:
        print("个人主分支已包含组织主分支，无需同步。")
        return

    pr = sync_request(target)
    if pr is None:
        if os.environ.get("GITHUB_EVENT_NAME") != "schedule" or os.environ.get("GITHUB_RUN_ATTEMPT") != "1":
            print("暂无审查 PR，等待下一次自然定时运行。")
            return
        if (
            os.environ.get("GITHUB_SHA") != current
            or remote_tip("origin") != current
            or remote_tip(SOURCE) != target
        ):
            print("定时运行期间分支发生变化，等待下一次核对。")
            return
        signal = Path(os.environ["RUNNER_TEMP"]) / "sync-review.txt"
        signal.write_text(f"{current}\n{target}\n", encoding="ascii")
        with Path(os.environ["GITHUB_OUTPUT"]).open("a", encoding="utf-8") as output:
            print(f"target={target}", file=output)
        print("已记录定时审查信号，等待本机建 PR。")
        return

    print(f"同步审查 PR #{pr['number']}")
    if common != current:
        print("主分支已分叉，保留双方提交，等待人工处理。")
        return
    if pr["state"] != "open" or pr["draft"] or pr["head"]["sha"] != target or not reviewed(target, pr):
        print("等待当前提交的审查及检查完成，已关闭的 PR 不会自动重开。")
        return

    # 审查期间两边均可能有新提交。再次读取 PR 与远端分支，不覆盖并发更新。
    latest = api(f"pulls/{pr['number']}")
    if (
        latest["state"] != "open"
        or latest["draft"]
        or latest["mergeable_state"] != "clean"
        or latest["head"]["sha"] != target
        or latest["base"]["sha"] != current
        or latest["base"]["ref"] != "main"
        or remote_tip(SOURCE) != target
        or remote_tip("origin") != current
    ):
        print("PR 尚不可合入或分支已变动，留待下一轮核对。")
        return
    run("git", "push", "origin", f"{target}:{BRANCH}")
    if remote_tip("origin") != target:
        raise SystemExit("推送后主分支与已审提交不一致，请检查并发更新")
    print(f"已快进 shiyi-log/main 到 {target}。")


if __name__ == "__main__":
    sync()
