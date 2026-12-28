"""在标签同步完成后，将组织的已发布版本及附件单向镜像到个人仓库。"""

import hashlib
import json
import re
import subprocess
import tempfile
from pathlib import Path
from typing import NamedTuple
from urllib.parse import quote

SOURCE = "shiyi-work/sub2api"
DEST = "shiyi-log/sub2api"
CHECKSUM_NAMES = {"sha256sums", "sha256sums.txt", "checksums.txt", "checksums.sha256"}
ARCHIVE_TAG = "manager-v0.7.1"
ARCHIVE_COMMIT = "6dc44aed8255fcd85554f47c8ebab52d75a8458a"
ARCHIVE_SUMS = "sha256:d31bb3079d2e54bd1f08b96e88d9f00c46e6e75f2e0eaab9496b6e9617502a87"

# 类型来自 Release 附件元数据。保留参数和大小写，传入 HTTP 请求头前验证语法。
_MEDIA_NAME = r"[A-Za-z0-9][A-Za-z0-9!#$&^_.+-]*"
_TOKEN = r"[!#$%&'*+.^_\x60|~0-9A-Za-z-]+"
_CONTENT_TYPE = re.compile(
    rf'{_MEDIA_NAME}/{_MEDIA_NAME}(?: *; *{_TOKEN}=(?:{_TOKEN}|"(?:[^"\\]|\\.)*"))*'
)


class _Asset(NamedTuple):
    name: str
    size: int
    digest: str
    content_type: str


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


def _asset(item) -> _Asset:
    name, size, digest = item["name"], item["size"], item.get("digest")
    _check(item["state"] == "uploaded" and type(size) is int and size >= 0, "附件尚未上传完成")
    _check(isinstance(name, str) and name and "/" not in name and "\\" not in name
           and name not in (".", "..") and name.isprintable(), "附件名无效")
    _check(re.fullmatch(r"sha256:[0-9a-f]{64}", digest or ""), "附件缺少 SHA-256")
    content_type = item.get("content_type")
    _check(isinstance(content_type, str) and content_type.isascii() and content_type.isprintable()
           and _CONTENT_TYPE.fullmatch(content_type), "附件 MIME 类型缺失或无效")
    return _Asset(name, size, digest, content_type)


def _assets(repo, rid):
    items = _api(repo, f"releases/{rid}/assets?per_page=100", pages=True)
    if repo == SOURCE and any(x["state"] != "uploaded" or not x.get("digest") for x in items):
        # 不过滤上传中的单项，否则其余附件可能恰好满足旧清单。
        return {}
    results = {_asset(item).name: item for item in items}
    _check(len(results) == len(items) == len({_id(item) for item in items}), "附件分页存在重复项")
    return results


def _manifest(assets):
    """草稿、发布回读和历史核验均按相同的附件字段比对。"""
    return {_asset(item) for item in assets.values()}


def _download(item, path):
    expected = _asset(item)
    with path.open("xb") as out:
        _gh(f"repos/{SOURCE}/releases/assets/{_id(item)}", "-H", "Accept: application/octet-stream", stdout=out)
    with path.open("rb") as stream:
        actual = "sha256:" + hashlib.file_digest(stream, "sha256").hexdigest()
    _check(path.stat().st_size == expected.size and actual == expected.digest, "组织附件下载校验失败")


def _complete(assets):
    """组织发布后仍可能在上传。清单自身的摘要及所有其他附件必须逐项一致。"""
    markers = [name for name in assets if name.casefold() in CHECKSUM_NAMES]
    if len(markers) != 1 or len(assets) < 2:
        return False
    marker = markers[0]
    expected = {n: item["digest"] for n, item in assets.items() if n != marker}
    with tempfile.TemporaryDirectory() as tmp:
        path = Path(tmp) / "checksums"
        _download(assets[marker], path)
        with path.open("rb") as stream:
            # 原名逐字匹配，清单内容绝不作为本地路径或命令使用。
            for line in stream:
                if not line.strip():
                    continue
                match = re.fullmatch(rb"([0-9a-fA-F]{64}) [ *](.+)", line.rstrip(b"\r\n"))
                if not match:
                    return False
                try:
                    name = match[2].decode("utf-8")
                except UnicodeDecodeError:
                    return False
                if expected.pop(name, None) != "sha256:" + match[1].decode("ascii").lower():
                    return False
        return not expected


def _copy(item, rid):
    expected = _asset(item)
    # 路径固定，文件名仅作查询参数。禁止采用 Release 返回的动态上传地址。
    with tempfile.TemporaryDirectory() as tmp:
        path = Path(tmp) / "asset"
        _download(item, path)
        url = f"https://uploads.github.com/repos/{DEST}/releases/{rid}/assets?name={quote(expected.name, safe='')}"
        response = _gh(url, "--method", "POST", "--input", str(path),
                       "-H", f"Content-Type: {expected.content_type}", stdout=subprocess.PIPE)
        _check(_asset(json.loads(response)) == expected, "个人仓库上传结果不一致")


def _metadata(release):
    return release["tag_name"], release["name"] or "", release["body"] or "", release["prerelease"]


def verify_published(origin, target):
    """只读核对已有发布。两端附件均独立分页，不能依赖列表内嵌的附件。"""
    _check(all(r and r["draft"] is False and r["published_at"] and type(r["prerelease"]) is bool
               for r in (origin, target)), "缺少已公开的版本")
    _check(_metadata(origin) == _metadata(target)
           and origin["target_commitish"] == target["target_commitish"], "已公开的版本信息冲突")
    sid, rid = _id(origin), _id(target)
    source = _assets(SOURCE, sid)
    if origin["tag_name"] == ARCHIVE_TAG:
        _check((sid, rid) == (501181938, 486864914) and not origin["prerelease"]
               and origin["target_commitish"] == ARCHIVE_COMMIT
               and source.get("SHA256SUMS", {}).get("digest") == ARCHIVE_SUMS,
               "历史归档身份或校验文件已变化")
    _check(_complete(source), "组织版本的附件清单不完整")
    _check(_manifest(_assets(DEST, rid)) == _manifest(source), "两仓已发布附件不一致")
    for repo, item in ((SOURCE, origin), (DEST, target)):
        now = _api(repo, f"releases/{_id(item)}")
        _check(_id(now) == _id(item) and _metadata(now) == _metadata(item)
               and all(now[k] == item[k] for k in ("draft", "published_at", "updated_at", "target_commitish")),
               "核验期间已发布版本发生变化")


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


def mirror_release(release: dict) -> bool:
    """未就绪返回 False。仅续传本同步器创建的草稿，不覆盖已发布的内容。"""
    sid = _id(release)
    tag, title, body, prerelease = _metadata(release)
    _check(tag != ARCHIVE_TAG, "非主线历史归档只能只读核验")
    _check(release["draft"] is False and release["published_at"] and type(prerelease) is bool, "组织版本未发布")
    _check(tag and tag.isprintable() and all(p not in ("", ".", "..") for p in tag.split("/")), "标签无效")
    ref = _tags(tag)
    origin = _api(SOURCE, f"releases/{sid}")
    _check(_id(origin) == sid and not origin["draft"] and origin["published_at"]
           and _metadata(origin) == _metadata(release), "组织版本已变化")
    source = _assets(SOURCE, sid)
    if not _complete(source):
        return False
    manifest = _manifest(source)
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
        _check(_manifest(existing) <= manifest, "个人草稿附件冲突")
        for name in sorted(source.keys() - existing.keys()):
            _draft(rid, draft_metadata)
            _copy(source[name], rid)
    else:
        _check(_metadata(target) == _metadata(origin), "个人已发布版本信息冲突")
    _check(_manifest(_assets(DEST, rid)) == manifest, "两仓附件清单不一致")
    now = _api(SOURCE, f"releases/{sid}")
    _check(_id(now) == sid and not now["draft"] and _metadata(now) == _metadata(origin)
           and _tags(tag) == ref, "组织版本或标签已变化")
    # 发布前复查清单本身及所有附件的摘要和 MIME，变化后留待下次完整重新核验。
    if now["updated_at"] != origin["updated_at"] or _manifest(_assets(SOURCE, sid)) != manifest:
        return False
    latest = not prerelease and _id(_api(SOURCE, "releases/latest")) == sid
    if target["draft"]:
        _draft(rid, draft_metadata)
        _check(_manifest(_assets(DEST, rid)) == manifest, "发布前草稿附件已变化")
        _api(DEST, path, "PATCH", {"draft": False, "name": title, "make_latest": "true" if latest else "false"})
    elif latest and _id(_api(DEST, "releases/latest")) != rid:
        _api(DEST, path, "PATCH", {"make_latest": "true"})
    final = _api(DEST, path)
    _check(_id(final) == rid and not final["draft"] and final["published_at"] and _metadata(final) == _metadata(origin)
           and _manifest(_assets(DEST, rid)) == manifest == _manifest(_assets(SOURCE, sid)), "发布回读不一致")
    if latest:
        _check(_id(_api(DEST, "releases/latest")) == rid, "个人仓库最新版未对齐")
    return True
