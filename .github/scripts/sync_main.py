"""从组织仓库单向同步经审查的 main、标签对象与已发布版本。"""

import argparse
import os
import re
import subprocess

from mirror_assets import DEST, SOURCE, mirror_release
from sync_review_agent import IDS, api, check_merge, git, require

MAIN = "refs/heads/main"
TAG = "refs/tags/"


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
    releases = [r for r in api(SOURCE, "releases?per_page=100", pages=True) if not r["draft"]]
    published = {TAG + release["tag_name"] for release in releases}
    tags = sorted(ref for ref in source if ref.startswith(TAG))
    require(published <= set(tags), "已发布版本没有对应标签")
    if tags:
        # 仅取得对象，不改动本地标签。包含两仓已共享的标签，以防事后补发越界版本。
        git("fetch", "--no-tags", url(SOURCE), *tags)
    for ref in tags:
        git("check-ref-format", ref)
        commit = git("rev-parse", "--verify", source[ref] + "^{commit}")
        try:
            ancestor(commit, target)
        except subprocess.CalledProcessError as exc:
            if exc.returncode != 1 or ref in missing or ref in published:
                raise RuntimeError(f"标签不在已合入主线上，拒绝同步 {ref}") from exc
            # 历史上双方已有、组织未发布的孤立标签只记录，不推送或发布。
            print(f"保留原有非主线标签 {ref}，不参与镜像")
    if bootstrap:
        missing = []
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
    pending = []
    for release in sorted(releases, key=lambda r: r["published_at"]):
        tag = release["tag_name"]
        ref = TAG + tag
        org, personal = refs(SOURCE), refs(DEST)
        require(org.get(MAIN) == target == personal.get(MAIN)
                and org.get(ref) == source[ref] == personal.get(ref), "发布前主分支或标签发生变化")
        try:
            if mirror_release(release):
                print(f"已核对 Release {tag}")
                continue
        except (RuntimeError, ValueError, OSError, KeyError, TypeError) as error:
            print(f"未能验证 {tag}，错误类型 {type(error).__name__}")
        pending.append(tag)
    require(not pending, f"存在未就绪或冲突的版本 {pending}")


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--bootstrap", action="store_true", help="在已核验的组织 main 上首次安装或同步工作流更新")
    args = parser.parse_args()
    try:
        synchronize(bootstrap=args.bootstrap)
    except (subprocess.SubprocessError, OSError, KeyError, IndexError, ValueError, TypeError) as error:
        raise SystemExit(f"镜像未完成，未强制覆盖。异常类型 {type(error).__name__}") from None
