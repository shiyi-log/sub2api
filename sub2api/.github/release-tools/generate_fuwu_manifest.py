#!/usr/bin/env python3
"""Build the manifest and checksum bundle consumed by Fuwu.

The release workflow already verifies each archive with GoReleaser's
``checksums.txt``.  Fuwu uses a small, stable contract of its own, so this
tool creates the root-level ``manifest.json`` and ``SHA256SUMS`` files from
the verified archive directory without copying GoReleaser metadata into the
public manifest.
"""

from __future__ import annotations

import argparse
import hashlib
import json
from pathlib import Path
import re


VERSION_RE = re.compile(r"(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)")
REVISION_RE = re.compile(r"[0-9a-fA-F]{40}")
REPOSITORY_RE = re.compile(r"[^/\s]+/[^/\s]+")
ARCHIVE_RE = re.compile(r"sub2api_[^/]+_(?:linux|windows|darwin)_(?:amd64|arm64)\.(?:tar\.gz|zip)")


def sha256(path: Path) -> str:
    """Return the SHA-256 digest of a release asset."""

    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def _validate_inputs(version: str, tag: str, revision: str, repository: str) -> None:
    if not VERSION_RE.fullmatch(version):
        raise ValueError("version must be a numeric MAJOR.MINOR.PATCH")
    if tag != f"v{version}":
        raise ValueError("tag must match v<version>")
    if not REVISION_RE.fullmatch(revision):
        raise ValueError("revision must be a 40 character hexadecimal value")
    if not REPOSITORY_RE.fullmatch(repository):
        raise ValueError("repository must be an owner/repository pair")


def generate(
    *,
    input_dir: Path,
    output_dir: Path,
    version: str,
    tag: str,
    revision: str,
    repository: str,
) -> tuple[dict, bytes]:
    """Generate a Fuwu v1 manifest and its matching checksum file.

    Only the archives produced by the release matrix are selected.  The
    directory also contains per-target provenance JSON files, and those are
    intentionally excluded from the public release assets.
    """

    _validate_inputs(version, tag, revision, repository)
    if not input_dir.is_dir():
        raise ValueError(f"release input directory does not exist: {input_dir}")

    assets = sorted(
        path for path in input_dir.iterdir() if path.is_file() and ARCHIVE_RE.fullmatch(path.name)
    )
    if not assets:
        raise ValueError("release input directory contains no Sub2API archives")

    entries = []
    sums_lines = []
    for path in assets:
        digest = sha256(path)
        entries.append({"path": path.name, "size": path.stat().st_size, "sha256": digest})
        sums_lines.append(f"{digest}  {path.name}\n")

    manifest = {
        "schemaVersion": 1,
        "repository": repository,
        "version": version,
        "tag": tag,
        "revision": revision.lower(),
        "releaseId": f"{repository}@{tag}",
        "draft": False,
        "prerelease": False,
        "assets": {"python": entries},
    }
    sums = "".join(sums_lines).encode("utf-8")

    output_dir.mkdir(parents=True, exist_ok=True)
    (output_dir / "manifest.json").write_text(
        json.dumps(manifest, ensure_ascii=False, separators=(",", ":")) + "\n",
        encoding="utf-8",
    )
    (output_dir / "SHA256SUMS").write_bytes(sums)
    return manifest, sums


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--input", dest="input_dir", type=Path, required=True)
    parser.add_argument("--output", dest="output_dir", type=Path, required=True)
    parser.add_argument("--version", required=True)
    parser.add_argument("--tag", required=True)
    parser.add_argument("--revision", required=True)
    parser.add_argument("--repository", required=True)
    args = parser.parse_args()
    generate(
        input_dir=args.input_dir,
        output_dir=args.output_dir,
        version=args.version,
        tag=args.tag,
        revision=args.revision,
        repository=args.repository,
    )


if __name__ == "__main__":
    main()
