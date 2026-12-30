"""Pack and unpack locally. Only the run-scoped transport needs AWS credentials."""
import fnmatch
import glob
import hashlib
import io
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile
import zipfile

env = os.environ
BUCKET = "shiyi-work-repos-apse1"
REGION = "ap-southeast-1"
REPOSITORY_ID = "1503367311"
PROJECT = f"sub2api/v1/{REPOSITORY_ID}/"
SHARED_PLAN_BYTES = 5_000_000_000
VERSION = r"[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?"
BINARY = re.compile(r"release-binary-((?:linux|darwin)-(?:amd64|arm64)|windows-amd64)")
SHA256 = re.compile(r"[a-f0-9]{64}")


def check_artifact(name):
    # Tooling and VERSION must come directly from the workflow, never S3.
    if name not in ("frontend-dist", "release-dry-run-report") and not BINARY.fullmatch(name):
        raise ValueError("Unsupported release artifact")


def run_prefix():
    if (env.get("GITHUB_REPOSITORY") != "shiyi-work/sub2api"
            or env.get("GITHUB_REPOSITORY_ID") != REPOSITORY_ID
            or env.get("ARTIFACT_BUCKET") != BUCKET or env.get("ARTIFACT_REGION") != REGION):
        raise ValueError("Unexpected repository or storage destination")
    for field in ("GITHUB_RUN_ID", "GITHUB_RUN_ATTEMPT"):
        if not re.fullmatch(r"[1-9][0-9]*", env.get(field, "")):
            raise ValueError("Invalid workflow run or attempt")
    return PROJECT + env["GITHUB_RUN_ID"] + "/"


def check_name(name):
    if not name or name in (".", "..") or re.search(r'[\\/:*?"<>|\x00-\x1f]', name):
        raise ValueError("Invalid artifact name")
    return name


def digest(path):
    with path.open("rb") as source:
        return hashlib.file_digest(source, "sha256").hexdigest()


def member_parts(name):
    parts = name.split("/")
    if any(part in ("", ".", "..") or ":" in part or "\\" in part for part in parts):
        raise ValueError("Unsafe or nonportable archive path")
    return parts


def files(paths):
    selected, roots = set(), []
    for line in paths.splitlines():
        if not line.strip():
            continue
        path = Path(os.path.abspath(line.strip()))
        if glob.has_magic(str(path.parent)):
            raise ValueError("Only filename globs are supported")
        wildcard = glob.has_magic(path.name)
        base = path if not wildcard and path.is_dir() else path.parent
        roots.append(base)
        for item in base.glob(path.name) if wildcard else [path]:
            if item.is_symlink():
                raise ValueError("Symlink input is not allowed")
            for f in item.rglob("*") if item.is_dir() else [item]:
                if f.is_symlink():
                    raise ValueError("Refusing symlink inside artifact")
                if not f.is_file() or any(p.startswith(".") for p in f.relative_to(base).parts):
                    continue
                if not f.resolve().is_relative_to(base.resolve()):
                    raise ValueError("File leaves artifact root")
                selected.add(f)
    if selected:
        root = Path(os.path.commonpath(roots))
        for f in sorted(selected):
            if f.suffix.lower() in (".key", ".p12", ".pfx", ".jks", ".keystore") or f.name in ("id_rsa", "id_ed25519"):
                raise ValueError("Unexpected key material")
            relative = f.relative_to(root).as_posix()
            member_parts(relative)
            yield f, relative


def check_stream(stream):
    # Also inspect bytes inside the platform archives. Keep secrets out of errors.
    tail = b""
    for chunk in iter(lambda: stream.read(1024 * 1024), b""):
        data = tail + chunk
        if re.search(rb"-----BEGIN [A-Z0-9 ]{0,40}PRIVATE KEY-----|"
                     rb"(?:AKIA|ASIA)[A-Z0-9]{16}|gh[pousr]_[a-zA-Z0-9]{36}", data):
            raise ValueError("Unexpected credential material")
        tail = data[-128:]


def check_archive(bundle, source, windows):
    """Check nested files. Only the producer has a checkout for Git blob comparisons."""
    sha = env["RELEASE_SHA"]
    if not re.fullmatch(r"[0-9a-f]{40}", sha):
        raise ValueError("Expected a full release commit SHA")
    binary = "sub2api.exe" if windows else "sub2api"
    seen = set()

    def member(name, stream):
        name = name.removeprefix("./")
        member_parts(name)
        if name in seen:
            raise ValueError("Duplicate release member")
        seen.add(name)
        if name == binary:
            check_stream(stream)
            return
        # GoReleaser ships documented sample templates, never a runtime config.
        allowed = (r"LICENSE|README(?:_[A-Z]+)?\.md|deploy/(?:\.env\.example|\.gitignore|"
                   r"config\.example\.yaml|docker-compose(?:\.dev|\.local|\.standalone)?\.yml|"
                   r"Caddyfile|Dockerfile|Makefile|codex-instructions\.md\.tmpl|"
                   r"sub2api(?:-datamanagementd)?\.service|(?:tests/)?[\w.-]+\.(?:md|sh)|"
                   r"tests/fixtures/(?:bin/(?:container|curl)|linux/(?:plutil|stat)))")
        if not re.fullmatch(allowed, name):
            raise ValueError("Unexpected release member")
        if source is None:
            # The relay has the producer digest, never a checkout of the build ref.
            check_stream(stream)
            return
        # Build hooks can change the checkout. Use original Git bytes, without
        # passing any job credentials or permitting a partial-clone fetch.
        blob = subprocess.run(
            ["git", "cat-file", "blob", f"{sha}:./{name}"], cwd=source, capture_output=True,
            env={"PATH": env["PATH"], "HOME": env["HOME"], "GIT_NO_LAZY_FETCH": "1",
                 "GIT_NO_REPLACE_OBJECTS": "1", "GIT_ALLOW_PROTOCOL": "",
                 "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.devnull})
        if blob.returncode or stream.read(len(blob.stdout) + 1) != blob.stdout:
            raise ValueError("Unexpected release member or changed template")
        check_stream(io.BytesIO(blob.stdout))

    if windows:
        with zipfile.ZipFile(bundle) as archive:
            for entry in archive.infolist():
                if entry.is_dir() or (entry.external_attr >> 16) & 0o170000 not in (0, 0o100000):
                    raise ValueError("Unexpected release entry type")
                with archive.open(entry) as stream:
                    member(entry.filename, stream)
    else:
        with tarfile.open(fileobj=bundle, mode="r:gz") as archive:
            for entry in archive:
                if not entry.isfile():
                    raise ValueError("Unexpected release entry type")
                with archive.extractfile(entry) as stream:
                    member(entry.name, stream)
    if binary not in seen:
        raise ValueError("Missing release binary")


def validate_members(name, names):
    """Apply the same allowlist before uploading and before writing downloaded files."""
    check_artifact(name)
    if name == "frontend-dist":
        directory = "backend/internal/web/dist"
        allowed = "index.html" in names and all(
            n in ("index.html", "logo.svg") or re.fullmatch(r"assets/[\w.-]+\.(?:js|css|svg)", n)
            for n in names)
    elif name == "release-dry-run-report":
        directory = "dist"
        required = {"artifacts.json", "metadata.json"}
        if env.get("SIMPLE_RELEASE") != "true":
            required.add("checksums.txt")
        allowed = required <= names <= required | {"checksums.txt"}
    else:
        directory = "matrix-output"
        target = name.removeprefix("release-binary-")
        goos, arch = target.split("-")
        version = env["RELEASE_VERSION"]
        if not re.fullmatch(VERSION, version):
            raise ValueError("Invalid release version")
        suffix = "zip" if goos == "windows" else "tar.gz"
        allowed = names == {f"sub2api_{version}_{goos}_{arch}.{suffix}", f"manifest-{target}.json"}
    if not allowed:
        raise ValueError("Unexpected artifact files")
    return directory


def validate_upload(name, entries):
    """Bind each workflow artifact to its expected source and file set."""
    names = {relative for _, relative in entries}
    workspace = Path(env["GITHUB_WORKSPACE"]).resolve()
    # Historical tags can have the application at the checkout root.
    source = workspace / "sub2api" if (workspace / "sub2api/.goreleaser.yaml").is_file() else workspace
    root = source / validate_members(name, names)
    if any(path.resolve() != root / relative for path, relative in entries):
        raise ValueError("Unexpected artifact source")
    validate_payload(name, names, lambda n: (root / n).open("rb"), source)


def validate_payload(name, names, open_member, source):
    # Bind the inner release manifest to the selected source even in the relay.
    if name == "release-dry-run-report" and env.get("DRY_RUN") != "true":
        raise ValueError("Expected dry run")
    if not BINARY.fullmatch(name):
        for path in names:
            with open_member(path) as stream:
                check_stream(stream)
        return
    target = name.removeprefix("release-binary-")
    goos, arch = target.split("-")
    manifest = f"manifest-{target}.json"
    archive, = names - {manifest}
    with open_member(manifest) as stream:
        data = stream.read(65537)
    if len(data) > 65536:
        raise ValueError("Unexpected release manifest size")
    check_stream(io.BytesIO(data))
    with open_member(archive) as stream:
        sha = hashlib.file_digest(stream, "sha256").hexdigest()
    expected = {"sha": env["RELEASE_SHA"], "version": env["RELEASE_VERSION"],
                "target": {"goos": goos, "goarch": arch}, "archive": archive, "sha256": sha}
    if json.loads(data) != expected:
        raise ValueError("Release manifest or checksum mismatch")
    with open_member(archive) as stream:
        check_archive(stream, source, goos == "windows")


def require_new_object(params, **kwargs):
    # upload_file does not expose the conditional-write header in ExtraArgs.
    params["IfNoneMatch"] = "*"


def protect_writes(client):
    for operation in ("PutObject", "CompleteMultipartUpload"):
        client.meta.events.register("before-parameter-build.s3." + operation, require_new_object)


def output(key, value):
    with open(env["GITHUB_OUTPUT"], "a", encoding="utf-8") as out:
        print(f"{key}={value}", file=out)


def pack(archive, *, required=True):
    name = env["ARTIFACT_NAME"]
    check_artifact(name)
    entries = list(files(env["ARTIFACT_PATH"]))
    if not entries:
        policy = env.get("ARTIFACT_MISSING", "error")
        if required or policy == "error":
            raise FileNotFoundError("No matching artifact files")
        if policy != "ignore":
            print("::warning::No matching artifact files")
        return None
    validate_upload(name, entries)
    level = int(env.get("ARTIFACT_LEVEL", "6"))
    method = zipfile.ZIP_DEFLATED if level else zipfile.ZIP_STORED
    archive.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(dir=archive.parent) as tmp:
        staged = Path(tmp) / "artifact.zip"
        with zipfile.ZipFile(staged, "x", method, compresslevel=level) as z:
            for f, relative in entries:
                z.write(f, relative)
            check_zip(z, name)
        if staged.stat().st_size > SHARED_PLAN_BYTES:
            raise ValueError("Artifact exceeds the shared 5 GB plan")
        sha = digest(staged)
        # Publish only the complete ZIP and fail if the output already exists.
        os.link(staged, archive)
        return sha


def expected_digest(value):
    # Must come from the producer job, never the object or its metadata.
    if not isinstance(value, str) or not SHA256.fullmatch(value):
        raise ValueError("Missing or invalid producer SHA-256")
    return value


def local_digest(archive):
    sha = expected_digest(env.get("ARTIFACT_EXPECTED_SHA256"))
    if archive.is_symlink() or not archive.is_file() or archive.suffix != ".zip":
        raise ValueError("Expected one regular ZIP file")
    if archive.stat().st_size > SHARED_PLAN_BYTES or digest(archive) != sha:
        raise ValueError("Artifact checksum mismatch or oversized artifact")
    return sha


def metadata(sha):
    if not all(re.fullmatch(r"[a-f0-9]{40}", env.get(key, "")) for key in ("GITHUB_SHA", "RELEASE_SHA")):
        raise ValueError("Expected full workflow and release commit SHAs")
    return {"sha256": expected_digest(sha), "revision": env["GITHUB_SHA"], "source": env["RELEASE_SHA"]}


def put(s3, bucket, prefix, archive, sha):
    key = prefix + env["GITHUB_RUN_ATTEMPT"] + "/" + env["ARTIFACT_NAME"] + ".zip"
    days = int(env.get("ARTIFACT_DAYS", "1"))
    if days not in (1, 3, 7, 14, 30, 90):
        raise ValueError("Unsupported retention period")
    s3.upload_file(str(archive), bucket, key, ExtraArgs={
        "ACL": "bucket-owner-full-control", "Metadata": metadata(sha), "Tagging": f"retention={days}",
        "ServerSideEncryption": "AES256", "ChecksumAlgorithm": "SHA256",
    })
    return key


def get_verified(s3, bucket, key, archive, sha):
    expected = metadata(sha)
    info = s3.head_object(Bucket=bucket, Key=key).get("Metadata") or {}
    if any(info.get(field) != value for field, value in expected.items()):
        raise ValueError("Artifact checksum or revision metadata mismatch")
    s3.download_file(bucket, key, str(archive))
    if digest(archive) != sha:
        raise ValueError("Artifact checksum mismatch")


def upload(s3, bucket, prefix, tmp):
    archive = tmp / "artifact.zip"
    sha = pack(archive, required=False)
    if sha:
        output("artifact-id", put(s3, bucket, prefix, archive, sha))
        output("digest", sha)


def keys(s3, bucket, prefix):
    for page in s3.get_paginator("list_objects_v2").paginate(Bucket=bucket, Prefix=prefix):
        for item in page.get("Contents", []):
            yield item["Key"]


def select(objects, prefix, attempt, name, pattern, exact, *, allow_missing=False):
    # A publisher-only retry must use the earlier successful build from this run.
    chosen = {}
    for key in objects:
        match = re.fullmatch(re.escape(prefix) + r"([1-9][0-9]*)/([^/]+)\.zip", key)
        if not match or int(match[1]) > attempt:
            continue
        label = check_name(match[2])
        if exact and key != exact or name and label != name:
            continue
        if pattern and not fnmatch.fnmatchcase(label, pattern):
            continue
        check_artifact(label)
        chosen[label] = max(chosen.get(label, (0, "")), (int(match[1]), key))
    if not chosen and not allow_missing:
        raise FileNotFoundError("No matching objects in this workflow run")
    return {label: pair[1] for label, pair in sorted(chosen.items())}


def check_zip(z, label):
    names = z.namelist()
    if len(set(names)) != len(names):
        raise ValueError("Duplicate archive entry")
    if sum(entry.file_size for entry in z.infolist()) > SHARED_PLAN_BYTES:
        raise ValueError("Unpacked artifact exceeds the shared 5 GB plan")
    validate_members(label, set(names))
    for entry in z.infolist():
        if entry.is_dir() or (entry.external_attr >> 16) & 0o170000 not in (0, 0o100000):
            raise ValueError("Unexpected archive entry type")
        member_parts(entry.filename)


def relay(prefix):
    name = env["ARTIFACT_NAME"]
    archive = Path(env["ARTIFACT_PATH"])
    sha = local_digest(archive)
    metadata(sha)  # Validate both revisions before using the AWS client.
    with zipfile.ZipFile(archive) as z:
        check_zip(z, name)
        validate_payload(name, set(z.namelist()), z.open, None)
    s3 = client()
    # An earlier attempt must match both commits and the producer digest.
    existing = select(keys(s3, BUCKET, prefix), prefix, int(env["GITHUB_RUN_ATTEMPT"]),
                      name, "", "", allow_missing=True)
    key = existing.get(name) or put(s3, BUCKET, prefix, archive, sha)
    # Keep the original file intact on failure. Never forward it as the readback.
    with tempfile.TemporaryDirectory(dir=archive.parent) as tmp:
        verified = Path(tmp) / "verified.zip"
        get_verified(s3, BUCKET, key, verified, sha)
        verified.replace(archive)
    output("artifact-id", key)


def extract(archive, root, written, label):
    if root.is_symlink():
        raise ValueError("Refusing symlink extraction root")
    root = root.resolve()
    with zipfile.ZipFile(archive) as z:
        check_zip(z, label)
        for entry in z.infolist():
            target = root / entry.filename
            if target.resolve() != target or target in written:
                raise ValueError("Linked or duplicate output path")
            target.parent.mkdir(parents=True, exist_ok=True)
            with z.open(entry) as src, target.open("wb") as dst:
                shutil.copyfileobj(src, dst)
            written.add(target)


class InvalidDigestMap(ValueError):
    """Invalid producer input, safe to report without the raw JSON."""


def parse_digest_map(raw):
    def unique_object(pairs):
        result = dict(pairs)
        if len(result) != len(pairs):
            raise ValueError("Duplicate artifact name")
        return result

    try:
        expected = json.loads(raw, object_pairs_hook=unique_object)
        if not isinstance(expected, dict) or not expected:
            raise ValueError("Expected a nonempty digest map")
        for value in expected.values():
            expected_digest(value)
    except (ValueError, RecursionError):
        raise InvalidDigestMap("Invalid producer digest map") from None
    return expected


def download(bucket, prefix, tmp):
    name, exact = env["ARTIFACT_NAME"], env["ARTIFACT_ID"]
    pattern = env["ARTIFACT_PATTERN"]
    if not name and not pattern and not exact:
        raise ValueError("An artifact name, key or explicit pattern is required")
    raw = env.get("ARTIFACT_EXPECTED_SHA256", "")
    # A bare SHA-256 can also be a valid JSON number. Recognize it first.
    expected = None if SHA256.fullmatch(raw) else parse_digest_map(raw)
    s3 = client()
    objects = select(keys(s3, bucket, prefix), prefix, int(env["GITHUB_RUN_ATTEMPT"]), name, pattern, exact)
    if expected is None:
        if len(objects) != 1:
            raise ValueError("Multiple downloads require a producer digest per artifact")
        expected = {next(iter(objects)): raw}
    elif expected.keys() != objects.keys():
        raise ValueError("Producer digest set does not match selected artifacts")
    dest = Path(env["ARTIFACT_PATH"])
    if dest.is_symlink():
        raise ValueError("Refusing symlink destination")
    flat = bool(name or exact or env["ARTIFACT_MERGE"].lower() == "true")
    written = set()
    for label, key in objects.items():
        archive = tmp / "artifact.zip"
        get_verified(s3, bucket, key, archive, expected[label])
        extract(archive, dest if flat else dest / label, written, label)
        print("Verified " + key)


def client():
    if not all(env.get(k) for k in ("AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN")):
        raise ValueError("Missing temporary AWS credentials")
    sys.path.insert(0, env["ARTIFACT_LIB"])
    import boto3
    from botocore.config import Config
    s3 = boto3.client("s3", region_name=REGION,
                      config=Config(retries={"mode": "standard", "max_attempts": 4}))
    protect_writes(s3)
    return s3


def main(command=None):
    if command == "pack":
        output("digest", pack(Path(env["ARTIFACT_ARCHIVE"])))
        return
    if command == "unpack":
        archive = Path(env["ARTIFACT_ARCHIVE"])
        local_digest(archive)
        extract(archive, Path(env["ARTIFACT_PATH"]), set(), env["ARTIFACT_NAME"])
        return
    if command is not None:
        raise ValueError("Invalid local command")
    prefix = run_prefix()
    op = env["ARTIFACT_OP"]
    if op not in ("upload", "download", "relay", "check-new"):
        raise ValueError("Invalid artifact operation")
    if op == "relay":
        relay(prefix)
        return
    if op in ("upload", "download") and env["ARTIFACT_NAME"]:
        check_artifact(env["ARTIFACT_NAME"])
    if op == "download" and env["ARTIFACT_ID"]:
        # Reject foreign keys before even listing this run.
        select([env["ARTIFACT_ID"]], prefix, int(env["GITHUB_RUN_ATTEMPT"]), "", "", "")
    if op == "check-new":
        s3 = client()
        # Look for an earlier build of this bundle only within this project.
        filename = check_name(env["ARTIFACT_NAME"]) + ".zip"
        bundle = re.compile(re.escape(PROJECT) + r"([1-9][0-9]*)/[1-9][0-9]*/" + re.escape(filename))
        for key in keys(s3, BUCKET, PROJECT):
            if match := bundle.fullmatch(key):
                raise RuntimeError(f"Bundle already exists, re-run the failed jobs of run {match[1]}")
        return
    with tempfile.TemporaryDirectory(dir=env["RUNNER_TEMP"]) as folder:
        if op == "download":
            download(BUCKET, prefix, Path(folder))
        else:
            upload(client(), BUCKET, prefix, Path(folder))


if __name__ == "__main__":
    try:
        main(*sys.argv[1:])
    except InvalidDigestMap as exc:
        sys.exit(str(exc))
