"""从已合并的组织 main 首次安装个人镜像，保留旧版 Mac 安装入口。"""

import os
import subprocess

from mirror_assets import DEST
from sync_main import MAIN, refs, synchronize
from sync_review_agent import api, git, require

WORKFLOW = "sync-shiyi-work-main.yml"


def install():
    require(not os.environ.get("GITHUB_ACTIONS"), "只能从已获授权的本机安装")
    login = subprocess.check_output(
        ["gh", "api", "--hostname", "github.com", "user", "--jq", ".login"], text=True, timeout=30
    ).strip()
    require(login == DEST.split("/")[0] and git("symbolic-ref", "HEAD") == MAIN,
            "请核对个人仓库所有者和当前本地 main")
    # 保护人工停用的个人 CI，防止镜像标签再次构建或发布。
    workflows = api(DEST, "actions/workflows?per_page=100")
    require(workflows["total_count"] == len(workflows["workflows"]), "工作流列表不完整")
    states = {w["path"]: w["state"] for w in workflows["workflows"]}
    for name in ("backend-ci", "security-scan", "manager-ci", "release", "cla"):
        require(states.get(f".github/workflows/{name}.yml") == "disabled_manually",
                f"个人工作流 {name} 尚未确认停用")
    synchronize(bootstrap=True)
    require(refs(DEST)[MAIN] == git("rev-parse", "HEAD"), "安装后个人 main 已变化")
    path = f"actions/workflows/{WORKFLOW}"
    workflow = api(DEST, path)
    require(workflow["path"] == f".github/workflows/{WORKFLOW}", "同步工作流路径不符")
    if workflow["state"] != "active":
        subprocess.run(["gh", "workflow", "enable", WORKFLOW, "--repo", DEST], check=True, timeout=60)
    require(api(DEST, path)["state"] == "active", "镜像工作流未启用")
    subprocess.run(["gh", "workflow", "run", WORKFLOW, "--repo", DEST, "--ref", "main"],
                   check=True, timeout=60)
    print("云端镜像已触发，请核对运行结果及两端标签和发布附件。")


if __name__ == "__main__":
    install()
