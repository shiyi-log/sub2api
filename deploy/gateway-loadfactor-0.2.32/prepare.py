"""校验官方 0.2.32 源码及负载补丁，在新目录生成可构建的网关源码。"""

import argparse
import hashlib
import io
import os
import subprocess
import tarfile
import tempfile
from pathlib import Path

COMMIT = "998890b2d8841464191cea06a297b27d39adb2f6"
URL = f"https://api.github.com/repos/Wei-Shaw/sub2api/tarball/{COMMIT}"
ARCHIVE_SHA256 = "832f4ea0b41f0f3ea14f610f962bfb8a57278c61ed03ac231b50e92d00d949d7"
PATCH_SHA256 = "5057618549c07aed03e2b498f30a8f6e2e8d63ba2b74053225cf4b8081573a97"
ROOT = f"Wei-Shaw-sub2api-{COMMIT[:7]}"
PATCHED = {
    "handler/admin/custom_admin_key_accounts.go": "67571ec648c3dd2dc5e25a36a41fb9a79579774782bac97b9f6ee8ad5a2c0e39",
    "handler/admin/custom_admin_key_accounts_test.go": "e2a912dbfaf3bbf5d8974c1964536b0e4d552c5167e6dc40cc9530f17b62e9f2",
    "repository/custom_admin_key_scope.go": "e9ff3f10e63dd7a86a02965b5df97ff8af4d1d33e0facd096b03fc42b2f097c6",
    "repository/custom_admin_key_scope_test.go": "8c407c6294b63128642094486426cbb114c08effd7ab84164635317f53f7c35c",
    "repository/custom_admin_key_permissions_test.go": "0d0d08c91a5ff353f5475470d3fd2396cbad9a35df5537b29051b73afe4986f3",
}


def verified(path: Path, digest: str) -> bytes:
    # 只处理校验过的同一份内容，避免校验之后重新打开已被替换的文件。
    with path.open("rb") as stream:
        data = stream.read(16 * 1024 * 1024)
    if hashlib.sha256(data).hexdigest() != digest:
        raise SystemExit(f"SHA-256 校验失败，已停止处理 {path.name}")
    return data


def prepare(output: Path, archive: Path | None) -> None:
    if os.path.lexists(output):
        raise SystemExit(f"输出路径已存在，请使用新目录 {output}")
    patch = verified(Path(__file__).with_name("load-factor-0.2.32.patch"), PATCH_SHA256)
    with tempfile.TemporaryDirectory(dir=output.parent) as tmp:
        if archive is None:
            archive = Path(tmp) / "official-source.tar.gz"
            subprocess.run(
                [
                    "curl", "--disable", "--fail", "--location", "--silent", "--show-error",
                    "--proto", "=https", "--proto-redir", "=https", "--max-time", "180",
                    "--max-filesize", "16777216", "--output", str(archive), URL,
                ],
                check=True,
            )
        raw = verified(archive, ARCHIVE_SHA256)
        with tarfile.open(fileobj=io.BytesIO(raw), mode="r:gz") as package:
            if package.pax_headers.get("comment") != COMMIT:
                raise SystemExit("归档提交编号不符")
            for item in package:
                parts = item.name.split("/")
                if parts[0] != ROOT or ".." in parts or not (item.isdir() or item.isfile()):
                    raise SystemExit("归档路径或文件类型不符合预期")
            package.extractall(tmp, filter="data")
        source = Path(tmp) / ROOT
        if (source / "backend/cmd/server/VERSION").read_text().strip() != "0.2.32":
            raise SystemExit("网关 VERSION 不符")

        # 即使用户在另一仓库内准备源码，也只在本次解包的目录里应用补丁。
        env = {"PATH": os.environ["PATH"], "GIT_CEILING_DIRECTORIES": str(source.parent.resolve())}
        subprocess.run(["git", "apply", "--whitespace=error", "-"], input=patch, cwd=source, env=env, check=True)
        for name, digest in PATCHED.items():
            verified(source / "backend/internal" / name, digest)
        source.rename(output)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("output", type=Path, help="尚不存在的输出目录，父目录必须存在")
    parser.add_argument("--archive", type=Path, help="已下载的官方源码 tar.gz，省略时从 GitHub 下载")
    args = parser.parse_args()
    prepare(args.output, args.archive)
    print(f"已验证官方提交 {COMMIT} 和全部五个补丁文件，源码位于 {args.output}")
