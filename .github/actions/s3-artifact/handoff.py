"""Bind temporary GitHub artifact IDs to producer digests before relay or unpack."""
import hashlib
import json
import os
from pathlib import Path
import re
import stat
import subprocess
import sys


def unique_object(pairs):
    result = dict(pairs)
    if len(result) != len(pairs):
        raise ValueError("Duplicate JSON key in artifact handoff")
    return result


def expected(kind):
    if kind == "frontend":
        return ["frontend-dist"]
    if kind == "report":
        return ["release-dry-run-report"]
    if kind != "binaries":
        raise ValueError("Unknown handoff kind")
    matrix = json.loads(os.environ["HANDOFF_MATRIX"], object_pairs_hook=unique_object)
    if not isinstance(matrix, dict) or set(matrix) != {"include"} or not isinstance(matrix["include"], list):
        raise ValueError("Unexpected build matrix")
    labels = []
    for target in matrix["include"]:
        if not isinstance(target, dict) or set(target) != {"goos", "goarch"}:
            raise ValueError("Invalid target")
        suffix = f"{target['goos']}-{target['goarch']}"
        if not re.fullmatch(r"(?:linux|darwin)-(?:amd64|arm64)|windows-amd64", suffix):
            raise ValueError("Unsupported target")
        labels.append("release-binary-" + suffix)
    if not labels or len(labels) != len(set(labels)):
        raise ValueError("Empty or duplicate build targets")
    return labels


def bindings(kind):
    labels = expected(kind)
    outputs = json.loads(os.environ["HANDOFF_BINDINGS"], object_pairs_hook=unique_object)
    if not isinstance(outputs, dict):
        raise ValueError("Expected a producer output map")
    if kind == "binaries":
        outputs = {k: v for k, v in outputs.items() if v != ""}
    if set(labels) != outputs.keys():
        raise ValueError("Artifact set differs from producer plan")
    result = {}
    ids = set()
    for label in labels:
        value = outputs[label]
        if not isinstance(value, str) or not re.fullmatch(r"[1-9][0-9]*:[0-9a-f]{64}(:[0-9a-f]{40}){2}", value):
            raise ValueError("Invalid producer artifact ID or digest")
        ident, digest, source, workflow = value.split(":")
        if source != os.environ["RELEASE_SHA"] or workflow != os.environ["GITHUB_SHA"]:
            raise ValueError("Producer and consumer commits differ")
        if ident in ids:
            raise ValueError("Duplicate artifact ID")
        ids.add(ident)
        result[label] = (ident, digest)
    return result


def main(command):
    kind = os.environ["HANDOFF_KIND"]
    artifacts = bindings(kind)
    if command == "plan":
        with open(os.environ["GITHUB_OUTPUT"], "a", encoding="utf-8") as output:
            print("ids=" + ",".join(i for i, _ in artifacts.values()), file=output)
        return
    if command not in ("relay", "unpack"):
        raise ValueError("Invalid handoff operation")
    folder = Path(os.environ["HANDOFF_DIR"]).absolute()
    paths = {label: folder / (label + ".zip") for label in artifacts}
    if folder.is_symlink() or not folder.is_dir() or set(folder.iterdir()) != set(paths.values()):
        raise ValueError("Unexpected handoff directory or file set")
    # Validate every download before the first transfer or extraction.
    for label, path in paths.items():
        info = path.lstat()
        if not stat.S_ISREG(info.st_mode) or info.st_nlink != 1:
            raise ValueError("Expected regular, unlinked ZIP files")
        with path.open("rb") as stream:
            if hashlib.file_digest(stream, "sha256").hexdigest() != artifacts[label][1]:
                raise ValueError("Handoff ZIP differs from producer digest")
    for label, path in paths.items():
        args = [sys.executable, "-I", str(Path(__file__).resolve().with_name("transfer.py"))]
        env = dict(os.environ, ARTIFACT_NAME=label, ARTIFACT_EXPECTED_SHA256=artifacts[label][1],
                   GITHUB_OUTPUT=os.devnull)
        if command == "relay":
            env.update(ARTIFACT_OP="relay", ARTIFACT_PATH=str(path), ARTIFACT_DAYS="3" if kind == "report" else "1")
        else:
            args.append("unpack")
            env = {k: v for k, v in env.items() if not k.startswith(("AWS_", "ACTIONS_ID_TOKEN_"))}
            env.update(ARTIFACT_ARCHIVE=str(path), ARTIFACT_PATH=os.environ["HANDOFF_DEST"])
        subprocess.run(args, env=env, check=True)


if __name__ == "__main__":
    main(*sys.argv[1:])
