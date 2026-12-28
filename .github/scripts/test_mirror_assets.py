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
            "id": 11, "name": "app.tar.gz", "state": "uploaded", "size": 3,
            "content_type": "application/x-gtar",
            "digest": "sha256:" + hashlib.sha256(b"abc").hexdigest(),
        }
        self.text = (self.asset["digest"][7:] + "  app.tar.gz\n").encode()
        self.marker = {
            "id": 12, "name": "SHA256SUMS", "state": "uploaded", "size": len(self.text),
            "content_type": "application/octet-stream",
            "digest": "sha256:" + hashlib.sha256(self.text).hexdigest(),
        }
        self.origin = [self.asset, self.marker]
        self.target = None
        self.existing = []
        self.actions = []
        self.refs = {mirror.SOURCE: "1" * 40, mirror.DEST: "1" * 40}
        self.latest = False
        self.enterContext(patch.object(mirror, "_api", self.api))
        self.enterContext(patch.object(mirror, "_gh", self.download))

    def download(self, endpoint, *args, stdout):
        self.assertEqual(endpoint, "repos/shiyi-work/sub2api/releases/assets/12")
        stdout.write(self.text)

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
            return mirror.mirror_release(self.source)

    def test_exact_release_twice(self):
        self.assertTrue(self.sync())
        self.assertTrue(self.sync())
        self.assertEqual(self.actions, ["POST", "SHA256SUMS", "app.tar.gz", "PATCH"])
        self.assertTrue(self.latest)
        self.assertEqual(mirror._metadata(self.source), mirror._metadata(self.target))

    def test_upload_preserves_mime_per_asset_including_parameters(self):
        self.marker["content_type"] = 'text/plain; charset=UTF-8; name="file list"'
        payloads = {11: b"abc", 12: self.text}

        def gh(endpoint, *args, stdout):
            header = args[args.index("-H") + 1]
            if "--input" not in args:
                self.assertEqual(header, "Accept: application/octet-stream")
                stdout.write(payloads[int(endpoint.rsplit("/", 1)[1])])
                return
            name = endpoint.split("?name=")[1]
            item = next(x for x in self.origin if x["name"] == name)
            self.assertEqual(header, "Content-Type: " + item["content_type"])
            self.assertEqual(Path(args[args.index("--input") + 1]).read_bytes(), payloads[item["id"]])
            self.upload(item, 9)
            return json.dumps(self.existing[-1]).encode()

        with patch.object(mirror, "_gh", gh):
            self.assertTrue(mirror.mirror_release(self.source))
            self.assertTrue(mirror.mirror_release(self.source))
        self.assertEqual(self.actions, ["POST", "SHA256SUMS", "app.tar.gz", "PATCH"])

    def test_invalid_mime_never_reaches_download_or_draft(self):
        for value in (None, 1, "", "  ", "text", "text/*", "text/plain\r\nX-Test: 1",
                      "text/plain\n", "text/plain; charset=", "text/plain; name=\"a\x00b\""):
            with self.subTest(value=value), patch.dict(self.asset, content_type=value):
                with patch.object(mirror, "_gh") as gh, self.assertRaisesRegex(RuntimeError, "MIME"):
                    self.sync()
                gh.assert_not_called()
        del self.marker["content_type"]
        with self.assertRaisesRegex(RuntimeError, "MIME"):
            self.sync()
        self.assertEqual(self.actions, [])

    def test_draft_with_different_mime_is_not_resumed(self):
        self.target = dict(self.source, name="sub2api-mirror-draft-7", id=9, draft=True, published_at=None)
        self.existing = [dict(self.asset, content_type="application/octet-stream")]
        with self.assertRaisesRegex(RuntimeError, "草稿附件冲突"):
            self.sync()
        self.assertEqual(self.actions, [])

    def test_mime_only_conflict_never_replaces_or_promotes_published_assets(self):
        self.target = dict(self.source, id=9)
        self.existing = copy.deepcopy(self.origin)
        self.existing[0]["content_type"] = "application/octet-stream"
        with self.assertRaisesRegex(RuntimeError, "附件清单不一致"):
            self.sync()
        with self.assertRaisesRegex(RuntimeError, "附件不一致"):
            mirror.verify_published(self.source, self.target)
        self.assertEqual(self.actions, [])

    def test_source_mime_changes_during_copy(self):
        def upload(item, rid):
            self.upload(item, rid)
            item["content_type"] = "application/zip"

        with patch.object(mirror, "_copy", upload):
            self.assertFalse(mirror.mirror_release(self.source))
        self.assertTrue(self.target["draft"])
        self.assertNotIn("PATCH", self.actions)

    def test_mime_changes_on_either_side_after_publish(self):
        def api(repo, path, method="GET", payload=None, pages=False):
            result = self.api(repo, path, method, payload, pages)
            if method == "PATCH":
                changed[0]["content_type"] = "application/zip"
            return result

        with patch.object(mirror, "_api", api):
            for side in (mirror.SOURCE, mirror.DEST):
                self.target, self.existing = None, []
                changed = self.origin if side == mirror.SOURCE else self.existing
                with self.subTest(side=side), patch.dict(self.asset), self.assertRaisesRegex(RuntimeError, "发布回读"):
                    self.sync()

    def test_archive_is_read_only_and_pinned(self):
        self.source.update(id=501181938, tag_name=mirror.ARCHIVE_TAG, target_commitish=mirror.ARCHIVE_COMMIT)
        self.target = dict(self.source, id=486864914)
        self.existing = [dict(self.asset, id=101), dict(self.marker, id=102)]
        with self.assertRaisesRegex(RuntimeError, "只能只读"):
            self.sync()
        with self.assertRaisesRegex(RuntimeError, "历史归档"):
            mirror.verify_published(self.source, self.target)
        with patch.object(mirror, "ARCHIVE_SUMS", self.marker["digest"]):
            mirror.verify_published(self.source, self.target)
            for item in (self.source, self.target):
                for change in ({"draft": True}, {"published_at": None}, {"body": "changed"},
                               {"id": 42}, {"target_commitish": "main"}, {"prerelease": True}):
                    with self.subTest(change=change), patch.dict(item, change), self.assertRaises(RuntimeError):
                        mirror.verify_published(self.source, self.target)
            with self.assertRaises(RuntimeError):
                mirror.verify_published(self.source, None)
            with patch.dict(self.existing[0], size=10), self.assertRaises(RuntimeError):
                mirror.verify_published(self.source, self.target)
            with patch.dict(self.existing[1], content_type="text/plain"), self.assertRaises(RuntimeError):
                mirror.verify_published(self.source, self.target)
            with patch.dict(self.asset, digest="sha256:" + "0" * 64), self.assertRaises(RuntimeError):
                mirror.verify_published(self.source, self.target)
        self.assertEqual(self.actions, [])

    def test_published_verification_reads_both_asset_lists(self):
        self.target = dict(self.source, id=9)
        self.existing = copy.deepcopy(self.origin)
        mirror.verify_published(self.source, self.target)
        with self.assertRaisesRegex(RuntimeError, "发生变化"):
            mirror.verify_published(dict(self.source, updated_at="older"), self.target)
        self.existing.append(dict(self.asset, name="extra", id=99))
        with self.assertRaisesRegex(RuntimeError, "附件不一致"):
            mirror.verify_published(self.source, self.target)
        self.assertEqual(self.actions, [])

    def test_prerelease_is_not_latest(self):
        self.source["prerelease"] = True
        self.sync()
        self.assertTrue(self.target["prerelease"])
        self.assertFalse(self.latest)

    def test_resume_own_draft(self):
        with patch.object(mirror, "_copy", side_effect=[None, RuntimeError()]):
            with self.assertRaises(RuntimeError):
                mirror.mirror_release(self.source)
        self.existing.append(dict(self.marker, id=101))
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
        for changes in ({"name": "../file"}, {"size": -1}):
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

    def test_wait_until_manifest_and_files_are_complete(self):
        for items in (
            [], [self.asset], [self.marker],
            [self.asset, dict(self.marker, state="starter")],
            [self.marker, dict(self.asset, digest=None)],
            [self.marker, self.asset, dict(self.asset, id=13, name="extra")],
            [self.marker, self.asset, dict(self.marker, id=13, name="checksums.txt")],
        ):
            self.origin = items
            self.assertIs(self.sync(), False)
            self.assertEqual(self.actions, [])
        self.origin = [self.asset, self.marker]
        self.assertTrue(self.sync())
        self.assertFalse(self.target["draft"])

    def test_manifest_must_list_exact_names_and_digests(self):
        original = self.text
        for payload in (
            b"", b"corrupt", original * 2, original.replace(b"app.tar.gz", b"../app.tar.gz"),
            original + b"0" * 64 + b"  missing\n", b"0" * 64 + b"  app.tar.gz\n",
        ):
            self.text = payload
            self.marker.update(size=len(payload), digest="sha256:" + hashlib.sha256(payload).hexdigest())
            self.assertIs(self.sync(), False)
            self.assertEqual(self.actions, [])
        self.text = original.replace(b"  ", b" *").replace(b"\n", b"\r\n")
        self.marker.update(name="checksums.txt", size=len(self.text),
                           digest="sha256:" + hashlib.sha256(self.text).hexdigest())
        self.assertTrue(self.sync())

    def test_checksum_file_itself_must_be_verified(self):
        self.text = self.text.upper()
        with self.assertRaises(RuntimeError):
            self.sync()
        self.assertEqual(self.actions, [])

    def test_upload_starts_during_mirror(self):
        def upload(item, rid):
            self.upload(item, rid)
            if item["name"] == "app.tar.gz":
                self.origin.append(dict(self.asset, id=13, name="extra", state="starter"))
        with patch.object(mirror, "_copy", upload):
            self.assertIs(mirror.mirror_release(self.source), False)
        self.assertTrue(self.target["draft"])
        self.origin.pop()
        self.assertTrue(self.sync())
        self.assertFalse(self.target["draft"])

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
        self.existing = [dict(self.asset, id=101), dict(self.marker, id=102)]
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
            with patch.dict(uploaded, content_type="application/octet-stream"), self.assertRaisesRegex(
                    RuntimeError, "上传结果不一致"):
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
