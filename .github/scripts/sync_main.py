"""从组织主分支同步到个人仓库。只建立审查 PR，满足检查后只做普通快进。"""

import json
import os
import subprocess
from typing import Any

PERSONAL = "shiyi-log/sub2api"
UPSTREAM = "shiyi-work/sub2api"
SOURCE = f"https://github.com/{UPSTREAM}.git"
BRANCH = "refs/heads/main"
REVIEW_APP = 6141786
REVIEW_NAME = "PR Agent - Review"


def run(*args: str) -> str:
    return subprocess.check_output(args, text=True).strip()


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


def reviewed(target: str) -> bool:
    """要求目标提交上存在指定 App 的完整检查，不能用其他来源的同名结果替代。"""
    pages = api(f"commits/{target}/check-runs?filter=latest&per_page=100", "--paginate", "--slurp")
    checks = [check for page in pages for check in page["check_runs"]]
    # 分页期间检查可能重跑或新增。缺页和重复记录均需下一轮重读。
    if any(page["total_count"] != len(checks) for page in pages) or len({c["id"] for c in checks}) != len(
        checks
    ):
        print("分页检查结果发生变化，暂不更新。")
        return False
    found = False
    for check in checks:
        if check["head_sha"] != target or check["status"] != "completed":
            return False
        if check["name"] == REVIEW_NAME and check["app"]["id"] == REVIEW_APP:
            # 个人仓库的审查 App 以 neutral 发布建议。缺失、跳过和失败均不能快进。
            if check["conclusion"] not in ("success", "neutral"):
                return False
            found = True
        elif check["conclusion"] not in ("success", "neutral", "skipped"):
            return False
    return found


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
        # 直接使用组织主分支，同一条 PR 可跟随后续组织提交，避免额外的同步分支。
        body = (
            "请审查组织主分支的最新提交。可快进时，检查完成后由工作流更新个人主分支。"
            "如有分叉，请人工处理。工作流不会批准或合并 PR。"
        )
        result = api(
            "pulls",
            "--method",
            "POST",
            "-f",
            "base=main",
            "-f",
            "head=shiyi-work:main",
            "-f",
            "title=同步 shiyi-work/main 到个人主分支",
            "-f",
            f"body={body}",
            "-F",
            "maintainer_can_modify=false",
        )
        print(f"已创建审查 PR #{result['number']}，本轮不更新主分支。")
        return

    print(f"同步审查 PR #{pr['number']}")
    if common != current:
        print("主分支已分叉，保留双方提交，等待人工处理。")
        return
    if pr["state"] != "open" or pr["draft"] or pr["head"]["sha"] != target or not reviewed(target):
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
