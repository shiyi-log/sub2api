import copy
import hashlib
import json
import unittest
from pathlib import Path
from unittest.mock import patch

import mirror_assets as mirror


class MirrorReleaseTests(unittest.TestCase):
    def setUp(self):
        self.source = {
            "id": 7, "name": "网关修复", "tag_name": "gateway-v0.2.32-loadfactor.1",
            "body": "原样保留\n", "draft": False, "prerelease": False, "target_commitish": "a" * 40,
            "published_at": "2026-12-26T00:00:00Z", "updated_at": "2026-12-26T00:00:00Z",
        }
        self.asset = {
            "id": 11, "name": "SHA256SUMS", "state": "uploaded", "size": 3,
            "digest": "sha256:" + hashlib.sha256(b"abc").hexdigest(),
        }
        self.origin = [self.asset]
        self.target = None
        self.existing = []
        self.actions = []
        self.refs = {mirror.SOURCE: "1" * 40, mirror.DEST: "1" * 40}
        self.latest = False
        self.enterContext(patch.object(mirror, "_api", self.api))

    def api(self, repo, path, method="GET", payload=None, pages=False):
        if path.startswith("git/ref/tags/"):
            return {"ref": "refs/tags/" + self.source["tag_name"],
                    "object": {"sha": self.refs[repo], "type": "tag"}}
        if method != "GET":
            self.assertEqual(repo, mirror.DEST)
            self.actions.append(method)
        if method == "POST":
            self.target = dict(payload, id=9, published_at=None)
        elif method == "PATCH":
            self.latest = payload["make_latest"] == "true"
            self.target.update(payload, published_at=self.source["published_at"])
        elif path == "releases/latest":
            return self.source if repo == mirror.SOURCE else self.target if self.latest else {"id": 99}
        elif path == "releases?per_page=100":
            self.assertTrue(pages)
            return [self.target] if self.target else []
        elif path.endswith("/assets?per_page=100"):
            self.assertTrue(pages)
            return self.origin if repo == mirror.SOURCE else self.existing
        return copy.deepcopy(self.source if repo == mirror.SOURCE else self.target)

    def upload(self, asset, rid):
        self.assertEqual(rid, 9)
        self.assertTrue(self.target["draft"])
        self.actions.append(asset["name"])
        self.existing.append(dict(asset, id=111 + len(self.existing)))

    def sync(self):
        with patch.object(mirror, "_copy", self.upload):
            mirror.mirror_release(self.source)

    def test_exact_release_twice(self):
        self.sync()
        self.sync()
        self.assertEqual(self.actions, ["POST", "SHA256SUMS", "PATCH"])
        self.assertTrue(self.latest)
        self.assertEqual(mirror._metadata(self.source), mirror._metadata(self.target))

    def test_prerelease_is_not_latest(self):
        self.source["prerelease"] = True
        self.sync()
        self.assertTrue(self.target["prerelease"])
        self.assertFalse(self.latest)

    def test_resume_own_draft(self):
        self.origin.append(dict(self.asset, id=12, name="app.tar.gz"))
        with patch.object(mirror, "_copy", side_effect=[None, RuntimeError()]):
            with self.assertRaises(RuntimeError):
                mirror.mirror_release(self.source)
        self.existing.append(dict(self.asset, id=101))
        self.sync()
        self.assertEqual(self.actions, ["POST", "app.tar.gz", "PATCH"])

    def test_published_conflicts(self):
        self.target = dict(self.source, id=9)
        with self.assertRaises(RuntimeError):
            self.sync()
        self.existing = [dict(self.asset, digest="sha256:" + "0" * 64)]
        with self.assertRaises(RuntimeError):
            self.sync()
        self.target["body"] = "其他版本"
        with self.assertRaises(RuntimeError):
            self.sync()
        self.assertEqual(self.actions, [])

    def test_draft_conflict(self):
        self.target = dict(self.source, draft=True, id=9)
        with self.assertRaises(RuntimeError):
            self.sync()
        self.assertEqual(self.actions, [])

    def test_invalid_inputs(self):
        for changes in ({"state": "starter"}, {"digest": None}, {"name": "../file"}, {"size": -1}):
            self.origin = [dict(self.asset, **changes)]
            with self.assertRaises(RuntimeError):
                self.sync()
        self.origin = [self.asset, self.asset]
        with self.assertRaises(RuntimeError):
            self.sync()
        self.origin = [self.asset]
        self.refs[mirror.SOURCE] = "2" * 40
        with self.assertRaises(RuntimeError):
            self.sync()
        self.assertEqual(self.actions, [])

    def test_source_moves_during_copy(self):
        def move(item, rid):
            self.upload(item, rid)
            self.refs[mirror.SOURCE] = self.refs[mirror.DEST] = "3" * 40
        with patch.object(mirror, "_copy", move), self.assertRaises(RuntimeError):
            mirror.mirror_release(self.source)
        self.assertTrue(self.target["draft"])

    def test_human_edit_before_publish(self):
        def edit(item, rid):
            self.upload(item, rid)
            self.target["body"] = "人工编辑"
        with patch.object(mirror, "_copy", edit), self.assertRaises(RuntimeError):
            mirror.mirror_release(self.source)
        self.assertTrue(self.target["draft"])
        self.assertNotIn("PATCH", self.actions)

    def test_latest_reconciled_without_reupload(self):
        self.target = dict(self.source, id=9)
        self.existing = [dict(self.asset, id=101)]
        self.sync()
        self.assertTrue(self.latest)
        self.assertEqual(self.actions, ["PATCH"])

    def test_download_and_upload_checked(self):
        payload = b"abc"
        uploaded = dict(self.asset)

        def gh(*args, stdout):
            if "--input" not in args:
                stdout.write(payload)
            else:
                self.assertEqual(Path(args[args.index("--input") + 1]).read_bytes(), payload)
                return json.dumps(uploaded).encode()

        with patch.object(mirror, "_gh", gh):
            mirror._copy(self.asset, 9)
            uploaded["size"] = 7
            with self.assertRaises(RuntimeError):
                mirror._copy(self.asset, 9)
            uploaded["size"] = 3
            payload = b"bad"
            with self.assertRaises(RuntimeError):
                mirror._copy(self.asset, 9)


if __name__ == "__main__":
    unittest.main()
