"""本机定时读取 GitHub 审查信号。只创建跨仓 PR，始终由 GitHub 工作流执行快进。"""

import os
import re
import subprocess
from datetime import UTC, datetime, timedelta

from sync_main import PERSONAL, UPSTREAM, api, run, sync_request

WORKFLOW = "sync-shiyi-work-main.yml"
SHA = re.compile("[0-9a-f]{40}")


def tip(repo: str) -> str:
    sha = run("gh", "api", f"repos/{repo}/git/ref/heads/main", "--jq", ".object.sha")
    if not SHA.fullmatch(sha):
        raise ValueError("主分支提交编号无效")
    return sha


def requested_heads(event: dict) -> tuple[str, str] | None:
    """只信任最近的首次定时运行和它自己生成的信号，不下载或执行远端文件。"""
    if (
        event["event"] != "schedule"
        or event["run_attempt"] != 1
        or event["status"] != "completed"
        or event["conclusion"] != "success"
        or event["path"] != f".github/workflows/{WORKFLOW}"
        or event["head_branch"] != "main"
        or event["repository"]["full_name"] != PERSONAL
        or event["head_repository"]["full_name"] != PERSONAL
    ):
        return None
    age = datetime.now(UTC) - datetime.fromisoformat(event["updated_at"].replace("Z", "+00:00"))
    if not timedelta(0) <= age < timedelta(hours=1):
        return None
    current = event["head_sha"]
    if not SHA.fullmatch(current):
        return None
    result = api(f"actions/runs/{int(event['id'])}/artifacts?per_page=100")
    if result["total_count"] != 1:
        return None
    artifact = result["artifacts"][0]
    prefix = f"sync-review-{current}-"
    if artifact["expired"] or not artifact["name"].startswith(prefix):
        return None
    target = artifact["name"][len(prefix) :]
    if not SHA.fullmatch(target) or target == current:
        return None
    return current, target


def tick() -> None:
    runs = api(f"actions/workflows/{WORKFLOW}/runs?event=schedule&branch=main&per_page=1")["workflow_runs"]
    if not runs:
        return
    event = runs[0]
    heads = requested_heads(event)
    if heads is None:
        return
    current, target = heads
    if sync_request(target) is not None:
        return
    if run("gh", "api", "user", "--jq", ".login") != "shiyi-log":
        raise ValueError("当前登录的 GitHub 账号不是个人仓库所有者")
    if tip(PERSONAL) != current or tip(UPSTREAM) != target:
        return
    proof = f"https://github.com/{PERSONAL}/actions/runs/{int(event['id'])}"
    result = api(
        "pulls",
        "--method",
        "POST",
        "-f",
        "base=main",
        "-f",
        "head=shiyi-work:main",
        "-f",
        f"title=同步 shiyi-work/main 到个人主分支（定时运行 {int(event['id'])}）",
        "-f",
        f"body=本机定时服务收到 [GitHub 定时信号]({proof})，请审查组织提交 `{target}`。检查完成后由个人仓库工作流核对并快进，分叉时保留双方历史。",
        "-F",
        "maintainer_can_modify=false",
    )
    if result["head"]["sha"] != target or result["base"]["sha"] != current:
        raise SystemExit(f"PR #{result['number']} 创建期间分支已变化，请核对信号 {event['id']}。")
    print(f"schedule={event['id']} target={target} PR=#{result['number']}", flush=True)


if __name__ == "__main__":
    # 由用户登录会话中的 gh 读取自身凭据，不传入或输出令牌。
    if os.environ.get("GITHUB_ACTIONS"):
        raise SystemExit("只允许在本机运行")
    try:
        tick()
    except (subprocess.SubprocessError, OSError, ValueError, KeyError, IndexError, TypeError) as exc:
        raise SystemExit(f"定时核对未完成，将自动重试。错误类型 {type(exc).__name__}") from None
