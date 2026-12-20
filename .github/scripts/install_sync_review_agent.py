"""在 macOS 用户会话安装本机定时服务，不设置登录即运行，也不复制凭据。"""

import os
import plistlib
import shutil
import subprocess
import sys
from pathlib import Path

LABEL = "cc.shiyi.sub2api-sync-review"


def install() -> None:
    if sys.platform != "darwin" or os.getuid() == 0 or sys.version_info < (3, 11):
        raise SystemExit("请以普通 macOS 用户使用 Python 3.11 或更新版本安装")
    gh = shutil.which("gh")
    if not gh:
        raise SystemExit("请先安装并登录 GitHub CLI")
    home = Path.home()
    dest = home / "Library" / "Application Support" / LABEL
    plist = home / "Library" / "LaunchAgents" / f"{LABEL}.plist"
    domain = f"gui/{os.getuid()}"
    env = {
        "HOME": str(home),
        "PATH": f"{Path(gh).parent}:/usr/bin:/bin:/usr/sbin:/sbin",
        "GH_HOST": "github.com",
        "GH_PROMPT_DISABLED": "1",
        "GH_NO_UPDATE_NOTIFIER": "1",
    }
    login = subprocess.check_output([gh, "api", "user", "--jq", ".login"], env=env, text=True, timeout=30)
    if login.strip() != "shiyi-log":
        raise SystemExit("请先确认当前用户登录了正确的 GitHub 账号")

    dest.mkdir(parents=True, mode=0o700, exist_ok=True)
    plist.parent.mkdir(parents=True, exist_ok=True)
    if plist.exists():
        loaded = subprocess.run(
            ["launchctl", "print", f"{domain}/{LABEL}"],
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
            check=False,
        )
        if loaded.returncode == 0:
            subprocess.run(["launchctl", "bootout", f"{domain}/{LABEL}"], check=True)
    for filename in ("sync_main.py", "sync_review_agent.py"):
        shutil.copyfile(Path(__file__).with_name(filename), dest / filename)
    # 固定运行安装时的已审源码，避免在切换工作树时执行其他分支上的文件。
    config = {
        "Label": LABEL,
        "ProgramArguments": [
            "/usr/bin/env",
            "-i",
            *(f"{k}={v}" for k, v in env.items()),
            sys.executable,
            "-E",
            "-s",
            "-B",
            str(dest / "sync_review_agent.py"),
        ],
        "WorkingDirectory": str(dest),
        "StartInterval": 60,
        "RunAtLoad": False,
        "StandardOutPath": str(dest / "review.log"),
        "StandardErrorPath": str(dest / "error.log"),
    }
    plist.write_bytes(plistlib.dumps(config))
    subprocess.run(["launchctl", "bootstrap", domain, str(plist)], check=True)
    print(f"已安装 {LABEL}，等待定时检查。")


if __name__ == "__main__":
    install()
