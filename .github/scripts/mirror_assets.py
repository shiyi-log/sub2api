"""在标签同步完成后，将组织的已发布版本及附件单向镜像到个人仓库。"""

import hashlib
import json
import re
import subprocess
import tempfile
from pathlib import Path
from urllib.parse import quote

SOURCE = "shiyi-work/sub2api"
DEST = "shiyi-log/sub2api"


def _check(ok, reason):
    if not ok:
        raise RuntimeError(reason)


def _gh(*args, **kwargs):
    # 不把 API 响应、附件临时下载链接或未经检查的远端文本复制到日志。
    try:
        p = subprocess.run(
            ["gh", "api", "--hostname", "github.com", *args],
            stderr=subprocess.PIPE, timeout=900, **kwargs,
        )
    except (OSError, subprocess.TimeoutExpired):
        raise RuntimeError("GitHub 请求未确认，请在下次运行时回读") from None
    _check(p.returncode == 0, "GitHub 请求失败，保留现状待复核")
    return p.stdout


def _api(repo, path, method="GET", payload=None, pages=False):
    args = ["--method", method, f"repos/{repo}/{path}"]
    if pages:
        args.extend(["--paginate", "--slurp"])
    if payload is not None:
        args.extend(["--input", "-"])
    body = json.dumps(payload).encode() if payload is not None else None
    data = json.loads(_gh(*args, input=body, stdout=subprocess.PIPE))
    return [item for page in data for item in page] if pages else data


def _id(item):
    value = item["id"]
    _check(type(value) is int and value > 0, "无效的 GitHub 资源编号")
    return value


def _asset(item):
    name, size, digest = item["name"], item["size"], item.get("digest")
    _check(item["state"] == "uploaded" and type(size) is int and size >= 0, "附件尚未上传完成")
    _check(isinstance(name, str) and name and "/" not in name and "\\" not in name
           and name not in (".", "..") and name.isprintable(), "附件名无效")
    _check(re.fullmatch(r"sha256:[0-9a-f]{64}", digest or ""), "附件缺少 SHA-256")
    return name, size, digest


def _assets(repo, rid):
    items = _api(repo, f"releases/{rid}/assets?per_page=100", pages=True)
    results = {_asset(item)[0]: item for item in items}
    _check(len(results) == len(items) == len({_id(item) for item in items}), "附件分页存在重复项")
    return results


def _copy(item, rid):
    name, size, digest = _asset(item)
    # 路径固定，文件名仅作查询参数。禁止采用 Release 返回的动态上传地址。
    with tempfile.TemporaryDirectory() as tmp:
        path = Path(tmp) / "asset"
        with path.open("xb") as out:
            _gh(f"repos/{SOURCE}/releases/assets/{_id(item)}", "-H", "Accept: application/octet-stream", stdout=out)
        with path.open("rb") as stream:
            actual = "sha256:" + hashlib.file_digest(stream, "sha256").hexdigest()
        _check(path.stat().st_size == size and actual == digest, "组织附件下载校验失败")
        url = f"https://uploads.github.com/repos/{DEST}/releases/{rid}/assets?name={quote(name, safe='')}"
        response = _gh(url, "--method", "POST", "--input", str(path),
                       "-H", "Content-Type: application/octet-stream", stdout=subprocess.PIPE)
        _check(_asset(json.loads(response)) == (name, size, digest), "个人仓库上传结果不一致")


def _metadata(release):
    return release["tag_name"], release["name"] or "", release["body"] or "", release["prerelease"]


def _tags(tag):
    refs = [_api(repo, "git/ref/tags/" + quote(tag, safe="/")) for repo in (SOURCE, DEST)]
    _check(all(r["ref"] == "refs/tags/" + tag for r in refs)
           and refs[0]["object"]["sha"] == refs[1]["object"]["sha"]
           and refs[0]["object"]["type"] == refs[1]["object"]["type"], "两仓标签对象不一致")
    return refs[0]["object"]["sha"]


def _draft(rid, expected):
    """只续传仍属于当前来源且尚未发布的草稿。"""
    item = _api(DEST, f"releases/{rid}")
    _check(_id(item) == rid and item["draft"] is True and not item["published_at"]
           and _metadata(item) == expected, "个人草稿已变化或不属于当前同步")


def mirror_release(release: dict) -> None:
    """仅续传本同步器创建的草稿。已发布内容只核验，不替换同名文件。"""
    sid = _id(release)
    tag, title, body, prerelease = _metadata(release)
    _check(release["draft"] is False and release["published_at"] and type(prerelease) is bool, "组织版本未发布")
    _check(tag and tag.isprintable() and all(p not in ("", ".", "..") for p in tag.split("/")), "标签无效")
    ref = _tags(tag)
    origin = _api(SOURCE, f"releases/{sid}")
    _check(_id(origin) == sid and not origin["draft"] and origin["published_at"]
           and _metadata(origin) == _metadata(release), "组织版本已变化")
    source = _assets(SOURCE, sid)
    manifest = {_asset(x) for x in source.values()}
    matches = [x for x in _api(DEST, "releases?per_page=100", pages=True) if x["tag_name"] == tag]
    _check(len(matches) <= 1, "个人仓存在同名版本冲突")
    marker = f"sub2api-mirror-draft-{sid}"
    draft_metadata = (tag, marker, body, prerelease)
    if matches:
        target = matches[0]
    else:
        target = _api(DEST, "releases", "POST", {
            "tag_name": tag, "target_commitish": origin["target_commitish"],
            "name": marker, "body": body, "draft": True, "prerelease": prerelease,
        })
    rid = _id(target)
    path = f"releases/{rid}"
    if target["draft"]:
        _check(_metadata(target) == draft_metadata, "存在不匹配的个人草稿")
        existing = _assets(DEST, rid)
        _check({_asset(x) for x in existing.values()} <= manifest, "个人草稿附件冲突")
        for name in sorted(source.keys() - existing.keys()):
            _draft(rid, draft_metadata)
            _copy(source[name], rid)
    else:
        _check(_metadata(target) == _metadata(origin), "个人已发布版本信息冲突")
    _check({_asset(x) for x in _assets(DEST, rid).values()} == manifest, "两仓附件清单不一致")
    now = _api(SOURCE, f"releases/{sid}")
    _check(_id(now) == sid and now["updated_at"] == origin["updated_at"] and not now["draft"]
           and _metadata(now) == _metadata(origin)
           and {_asset(x) for x in _assets(SOURCE, sid).values()} == manifest
           and _tags(tag) == ref, "组织版本或标签已变化")
    latest = not prerelease and _id(_api(SOURCE, "releases/latest")) == sid
    if target["draft"]:
        _draft(rid, draft_metadata)
        _check({_asset(x) for x in _assets(DEST, rid).values()} == manifest, "发布前草稿附件已变化")
        _api(DEST, path, "PATCH", {"draft": False, "name": title, "make_latest": "true" if latest else "false"})
    elif latest and _id(_api(DEST, "releases/latest")) != rid:
        _api(DEST, path, "PATCH", {"make_latest": "true"})
    final = _api(DEST, path)
    _check(_id(final) == rid and not final["draft"] and final["published_at"] and _metadata(final) == _metadata(origin)
           and {_asset(x) for x in _assets(DEST, rid).values()} == manifest, "发布回读不一致")
    if latest:
        _check(_id(_api(DEST, "releases/latest")) == rid, "个人仓库最新版未对齐")
