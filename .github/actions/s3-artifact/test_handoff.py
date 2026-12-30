"""Offline checks for temporary GitHub handoffs. Transfer commands are mocked."""
import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch
import zipfile

import handoff


class Handoff(unittest.TestCase):
    def setUp(self):
        root = Path(self.enterContext(tempfile.TemporaryDirectory())).resolve()
        self.folder = root / "downloads"
        self.folder.mkdir()
        self.output = root / "output"
        self.enterContext(patch.dict(os.environ, clear=True, HANDOFF_DIR=str(self.folder),
                                     HANDOFF_DEST=str(root / "dist"), GITHUB_OUTPUT=str(self.output),
                                     RELEASE_VERSION="1.2.3", RELEASE_SHA="a" * 40, GITHUB_SHA="b" * 40))
        self.run_child = self.enterContext(patch.object(subprocess, "run"))

    def stage(self, kind, targets=()):
        if kind == "binaries":
            matrix = [{"goos": os_, "goarch": arch} for os_, arch in targets]
            os.environ["HANDOFF_MATRIX"] = json.dumps({"include": matrix})
            labels = [f"release-binary-{os_}-{arch}" for os_, arch in targets]
        else:
            labels = ["frontend-dist" if kind == "frontend" else "release-dry-run-report"]
        bindings = {}
        for index, label in enumerate(labels, 1):
            path = self.folder / (label + ".zip")
            with zipfile.ZipFile(path, "w") as z:
                z.writestr("fixture", label)
            digest = hashlib.sha256(path.read_bytes()).hexdigest()
            bindings[label] = f"{index}:{digest}:{os.environ['RELEASE_SHA']}:{os.environ['GITHUB_SHA']}"
        os.environ.update(HANDOFF_KIND=kind, HANDOFF_BINDINGS=json.dumps(bindings))
        return bindings

    def test_stale_job_outputs_rejected_before_listing_or_transfer(self):
        self.stage("frontend")
        for field in ("GITHUB_SHA", "RELEASE_SHA"):
            for operation in ("plan", "relay", "unpack"):
                with patch.dict(os.environ, {field: "c" * 40}), self.assertRaisesRegex(ValueError, "commits differ"):
                    handoff.main(operation)
        self.run_child.assert_not_called()
        self.assertFalse(self.output.exists())

    def test_full_matrix_order_and_digest_binding(self):
        targets = [("linux", "amd64"), ("linux", "arm64"), ("darwin", "arm64"),
                   ("darwin", "amd64"), ("windows", "amd64")]
        bindings = self.stage("binaries", targets)
        os.environ["HANDOFF_BINDINGS"] = json.dumps(dict(reversed(bindings.items())))
        handoff.main("plan")
        self.assertEqual(self.output.read_text(), "ids=1,2,3,4,5\n")
        self.run_child.assert_not_called()
        handoff.main("relay")
        self.assertEqual(self.run_child.call_count, 5)
        for label, call in zip(bindings, self.run_child.call_args_list):
            self.assertEqual(call.args[0], [sys.executable, "-I", str(Path(handoff.__file__).with_name("transfer.py"))])
            self.assertTrue(call.kwargs["check"])
            env = call.kwargs["env"]
            self.assertEqual(env["ARTIFACT_NAME"], label)
            self.assertEqual(env["ARTIFACT_PATH"], str(self.folder / (label + ".zip")))
            self.assertEqual(env["ARTIFACT_EXPECTED_SHA256"], bindings[label].split(":")[1])
            self.assertEqual((env["ARTIFACT_OP"], env["ARTIFACT_DAYS"], env["GITHUB_OUTPUT"]),
                             ("relay", "1", os.devnull))
            self.assertEqual(env["RELEASE_SHA"], "a" * 40)

    def test_simple_matrix_and_unpack(self):
        bindings = self.stage("binaries", [("linux", "amd64")])
        bindings["release-binary-linux-arm64"] = ""
        os.environ.update(HANDOFF_BINDINGS=json.dumps(bindings), AWS_SESSION_TOKEN="fixture",
                          ACTIONS_ID_TOKEN_REQUEST_URL="fixture")
        handoff.main("plan")
        self.assertEqual(self.output.read_text(), "ids=1\n")
        handoff.main("unpack")
        self.run_child.assert_called_once()
        call = self.run_child.call_args
        self.assertEqual(call.args[0][-1], "unpack")
        env = call.kwargs["env"]
        self.assertEqual(env["ARTIFACT_ARCHIVE"], str(self.folder / "release-binary-linux-amd64.zip"))
        self.assertEqual(env["ARTIFACT_PATH"], os.environ["HANDOFF_DEST"])
        self.assertEqual(env["RELEASE_VERSION"], "1.2.3")
        self.assertNotIn("AWS_SESSION_TOKEN", env)
        self.assertNotIn("ACTIONS_ID_TOKEN_REQUEST_URL", env)

    def test_report_and_wrong_producer(self):
        self.stage("report")
        os.environ["HANDOFF_KIND"] = "frontend"
        with self.assertRaises(ValueError):
            handoff.main("relay")
        self.run_child.assert_not_called()
        os.environ["HANDOFF_KIND"] = "report"
        handoff.main("relay")
        self.assertEqual(self.run_child.call_args.kwargs["env"]["ARTIFACT_DAYS"], "3")

    def test_reject_invalid_ids_digests_and_duplicate_json(self):
        self.stage("frontend")
        digest = "a" * 64 + ":" + "a" * 40 + ":" + "b" * 40
        for bad in ("0:" + digest, "01:" + digest, "1:" + digest.upper(), "1:" + digest + "\n",
                    "1:" + digest[:63], 1, None):
            with self.subTest(bad=bad), self.assertRaises(ValueError):
                os.environ["HANDOFF_BINDINGS"] = json.dumps({"frontend-dist": bad})
                handoff.main("plan")
        os.environ["HANDOFF_BINDINGS"] = '{"frontend-dist":"", "frontend-dist":"1:' + digest + '"}'
        with self.assertRaises(ValueError):
            handoff.main("plan")
        self.assertFalse(self.output.exists())

    def test_reject_missing_extra_and_duplicate_ids_or_targets(self):
        bindings = self.stage("binaries", [("linux", "amd64"), ("linux", "arm64")])
        first, second = bindings
        for bad in ({}, {first: bindings[first]}, {**bindings, "extra": "3:" + "c" * 64},
                    {**bindings, second: "1:" + bindings[second].split(":", 1)[1]}):
            with self.subTest(bad=bad), patch.dict(os.environ, HANDOFF_BINDINGS=json.dumps(bad)):
                with self.assertRaises(ValueError):
                    handoff.main("plan")
        for targets in ([], [{"goos": "linux", "goarch": "amd64"}] * 2, [{"goos": "../linux", "goarch": "amd64"}]):
            with self.subTest(targets=targets), self.assertRaises(ValueError):
                os.environ["HANDOFF_MATRIX"] = json.dumps({"include": targets})
                handoff.main("plan")
        self.assertFalse(self.output.exists())

    def test_all_files_verified_before_first_transfer(self):
        self.stage("binaries", [("linux", "amd64"), ("linux", "arm64")])
        last = self.folder / "release-binary-linux-arm64.zip"
        last.write_bytes(b"substitution")
        for operation in ("relay", "unpack"):
            with self.assertRaisesRegex(ValueError, "digest"):
                handoff.main(operation)
        last.unlink()
        with self.assertRaisesRegex(ValueError, "file set"):
            handoff.main("relay")
        self.run_child.assert_not_called()

    def test_reject_unexpected_files_and_links(self):
        self.stage("frontend")
        path = self.folder / "frontend-dist.zip"
        other = self.folder / "extra"
        other.touch()
        with self.assertRaises(ValueError):
            handoff.main("relay")
        other.unlink()
        target = path.rename(self.folder.parent / "original.zip")
        for link in (path.symlink_to, path.hardlink_to):
            link(target)
            with self.assertRaises(ValueError):
                handoff.main("relay")
            path.unlink()
        self.run_child.assert_not_called()


class HandoffProcesses(unittest.TestCase):
    """Exercise the same isolated Python invocations as the jobs, using a local S3 stand-in."""

    def test_synthetic_page_through_transfer_and_retry(self):
        root = Path(self.enterContext(tempfile.TemporaryDirectory())).resolve()
        scripts = Path(__file__).resolve().parent
        sdk = root / "fake-sdk"
        (sdk / "botocore").mkdir(parents=True)
        (sdk / "botocore/__init__.py").touch()
        (sdk / "botocore/config.py").write_text("def Config(**kwargs): return kwargs\n")
        (sdk / "boto3.py").write_text("""
import json
from pathlib import Path
import shutil
from unittest.mock import Mock

def client(service, region_name, config):
    assert service == "s3" and region_name == "ap-southeast-1"
    return Bucket()

class Bucket:
    meta = Mock()
    root = Path("fake-bucket")
    prefix = "sub2api/v1/1503367311/123/"

    def get_paginator(self, operation):
        assert operation == "list_objects_v2"
        return self

    def paginate(self, Bucket, Prefix):
        assert Bucket == "shiyi-work-repos-apse1" and Prefix == self.prefix
        yield {"Contents": [{"Key": str(p.relative_to(self.root))} for p in (self.root / Prefix).glob("*/*.zip")]}

    def upload_file(self, src, bucket, key, ExtraArgs):
        assert bucket == "shiyi-work-repos-apse1" and key == self.prefix + "1/frontend-dist.zip"
        assert ExtraArgs["ACL"] == "bucket-owner-full-control"
        path = self.root / key
        path.parent.mkdir(parents=True)
        with path.open("xb") as dest:
            dest.write(Path(src).read_bytes())
        path.with_suffix(".json").write_text(json.dumps(ExtraArgs))

    def head_object(self, Bucket, Key):
        return json.loads((self.root / Key).with_suffix(".json").read_text())

    def download_file(self, bucket, key, dest):
        shutil.copyfile(self.root / key, dest)
""")
        output = root / "outputs"
        env = {"GITHUB_OUTPUT": str(output), "GITHUB_WORKSPACE": str(root), "RUNNER_TEMP": str(root),
               "GITHUB_SHA": "a" * 40, "RELEASE_SHA": "b" * 40, "GITHUB_RUN_ID": "123",
               "GITHUB_REPOSITORY": "shiyi-work/sub2api", "GITHUB_REPOSITORY_ID": "1503367311"}

        def run(script, command, **extra):
            subprocess.run([sys.executable, "-B", "-I", str(scripts / script), command],
                           cwd=root, env=env | extra, check=True, timeout=15)

        src = root / "backend/internal/web/dist"
        src.mkdir(parents=True)
        (src / "index.html").write_bytes(b"synthetic page")
        archive = root / "handoff/frontend-dist.zip"
        run("transfer.py", "pack", ARTIFACT_NAME="frontend-dist", ARTIFACT_PATH=str(src),
            ARTIFACT_ARCHIVE=str(archive))
        digest = hashlib.sha256(archive.read_bytes()).hexdigest()
        self.assertEqual(output.read_text(), f"digest={digest}\n")
        binding = f"101:{digest}:{env['RELEASE_SHA']}:{env['GITHUB_SHA']}"
        env.update(HANDOFF_BINDINGS=json.dumps({"frontend-dist": binding}), HANDOFF_KIND="frontend",
                   HANDOFF_DIR=str(archive.parent))
        run("handoff.py", "plan")
        self.assertIn("ids=101\n", output.read_text())
        for attempt in ("1", "2"):
            run("handoff.py", "relay", GITHUB_RUN_ATTEMPT=attempt, ARTIFACT_LIB=str(sdk),
                ARTIFACT_BUCKET="shiyi-work-repos-apse1", ARTIFACT_REGION="ap-southeast-1",
                AWS_ACCESS_KEY_ID="fixture", AWS_SECRET_ACCESS_KEY="fixture", AWS_SESSION_TOKEN="fixture")
        self.assertEqual(len(list((root / "fake-bucket").rglob("*.zip"))), 1)
        run("handoff.py", "unpack", HANDOFF_DEST=str(root / "verified"))
        self.assertEqual((root / "verified/index.html").read_bytes(), b"synthetic page")
