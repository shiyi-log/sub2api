"""从组织仓库单向同步经审查的 main、标签对象与已发布版本。"""

import argparse
import json
import os
import re
import subprocess

from mirror_assets import DEST, SOURCE, mirror_release

MAIN = "refs/heads/main"
TAG = "refs/tags/"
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


def url(repo):
    return f"https://github.com/{repo}.git"


def refs(repo):
    found = {}
    for line in git("ls-remote", "--refs", url(repo), MAIN, TAG + "*").splitlines():
        sha, name = line.split("\t")
        require(re.fullmatch("[a-f0-9]{40}", sha) and name not in found, "远端引用不唯一或格式错误")
        found[name] = sha
    require(MAIN in found, "未找到远端 main")
    return found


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


def ancestor(base, tip):
    git("merge-base", "--is-ancestor", base, tip)


def synchronize(*, bootstrap=False):
    for repo, rid in IDS.items():
        meta = api(repo, "")
        require(meta["id"] == rid and meta["full_name"] == repo and meta["default_branch"] == "main",
                "仓库身份或默认分支变化")
    source, dest = refs(SOURCE), refs(DEST)
    target = source[MAIN]
    if bootstrap:
        require(not os.getenv("GITHUB_ACTIONS") and git("rev-parse", "HEAD") == target
                and git("status", "--porcelain") == "", "首次安装须使用干净的组织合并提交")
    else:
        require(os.environ.get("GITHUB_REPOSITORY") == DEST and os.environ.get("GITHUB_REF") == MAIN
                and os.environ.get("GITHUB_EVENT_NAME") in ("schedule", "workflow_dispatch")
                and os.environ.get("GITHUB_SHA") == dest[MAIN] == git("rev-parse", "HEAD"),
                "仅允许在个人 main 的定时或手动任务中运行")
    missing = sorted(ref for ref in source if ref.startswith(TAG) and ref not in dest)
    for ref in source.keys() & dest.keys():
        if ref.startswith(TAG):
            require(source[ref] == dest[ref], f"同名标签指向不同对象 {ref}")
    if dest[MAIN] != target:
        git("fetch", "--no-tags", url(SOURCE), MAIN)
        require(git("rev-parse", "FETCH_HEAD") == target, "组织 main 在核验期间变化")
        ancestor(dest[MAIN], target)
        # 一轮可能追上数个合并，不能用最后一个候选的结果代替整段历史。
        commits = git("rev-list", "--first-parent", "--reverse", dest[MAIN] + ".." + target).splitlines()
        require(commits and git("rev-parse", commits[0] + "^1") == dest[MAIN],
                "个人 main 不是组织主线上的快进起点")
        for sha in commits:
            check_merge(sha)
    if bootstrap:
        # 首次安装只更新工作流所在的 main，后续标签和发布由云端任务自动同步。
        missing = []
    # 标签必须指向已同步主线的提交，禁止复制未合入的临时分支。
    for ref in missing:
        git("check-ref-format", ref)
        git("fetch", "--no-tags", url(SOURCE), ref)
        require(git("rev-parse", "FETCH_HEAD") == source[ref], "组织标签在核验期间变化")
        ancestor(git("rev-parse", source[ref] + "^{commit}"), target)
    if missing or dest[MAIN] != target:
        require(refs(SOURCE) == source and refs(DEST) == dest, "推送前远端已变化")
        changes = ([MAIN] if dest[MAIN] != target else []) + missing
        # 固定 HTTPS 目标，只推送已验证对象。原子普通推送不改写分叉或已存在的标签。
        git("push", "--atomic", "--no-follow-tags", url(DEST), *(f"{source[r]}:{r}" for r in changes))
        dest = refs(DEST)
    expected = {MAIN: target} if bootstrap else source
    require(refs(SOURCE) == source and all(dest.get(r) == s for r, s in expected.items()),
            "主分支或标签回读不一致")
    print(f"main {target}，本轮新增标签 {len(missing)}")
    if bootstrap:
        return
    releases = api(SOURCE, "releases?per_page=100", pages=True)
    for release in sorted((r for r in releases if not r["draft"]), key=lambda r: r["published_at"]):
        ref = TAG + release["tag_name"]
        require(ref in source, "已发布版本没有对应标签")
        require(refs(SOURCE).get(MAIN) == target == refs(DEST).get(MAIN), "发布前主分支发生变化")
        mirror_release(release)
        print(f"已核对 Release {release['tag_name']}")


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--bootstrap", action="store_true", help="在已核验的组织 main 上首次安装或同步工作流更新")
    args = parser.parse_args()
    try:
        synchronize(bootstrap=args.bootstrap)
    except (subprocess.SubprocessError, OSError, KeyError, IndexError, ValueError, TypeError) as error:
        raise SystemExit(f"镜像未完成，未强制覆盖。异常类型 {type(error).__name__}") from None
