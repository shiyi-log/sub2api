"""组织仓库审查和检查必须匹配实际合并的候选。"""

import unittest
from unittest.mock import patch

import sync_review_agent as sync


class ReviewTests(unittest.TestCase):
    def setUp(self):
        self.pr = {
            "number": 1, "title": "ready", "created_at": "2026-01-01",
            "head": {"sha": "commit", "ref": "feature", "repo": {"id": sync.IDS[sync.DEST]}},
            "base": {"ref": "main", "repo": {"id": sync.IDS[sync.SOURCE]}},
            "merged_at": "2026-01-03", "merge_commit_sha": "merged",
        }
        self.checks = []
        self.runs = []
        for suite, (path, jobs) in enumerate(sync.REQUIRED.items(), 20):
            self.runs.append(dict(id=suite, head_sha="commit", head_branch="feature", path=path,
                                  head_repository=self.pr["head"]["repo"], repository=self.pr["base"]["repo"],
                                  created_at="2026-01-02", event="pull_request", pull_requests=[],
                                  display_title="ready", status="completed", conclusion="success",
                                  check_suite_id=suite))
            for name in jobs:
                self.checks.append(dict(id=len(self.checks) + 1, name=name, head_sha="commit", started_at="2026-01-02",
                                        app={"id": sync.ACTIONS}, check_suite={"id": suite},
                                        conclusion="success", status="completed"))
        self.checks.append(dict(id=99, name="PR Agent - Review", head_sha="commit", started_at="2026-01-02",
                                app={"id": sync.APP}, conclusion="success", status="completed"))
        self.enterContext(patch.object(sync, "api", side_effect=self.api))

    def api(self, repo, path, **kwargs):
        self.assertEqual(sync.SOURCE, repo)
        if path == "commits/merged/pulls?per_page=100":
            return [self.pr]
        root, _, page = path.partition("&page=")
        if root == "commits/commit/check-runs?filter=latest&per_page=100":
            field, items = "check_runs", self.checks
        elif root == "actions/runs?event=pull_request&head_sha=commit&per_page=100":
            field, items = "workflow_runs", self.runs
        else:
            self.fail(path)
        start = (int(page or 1) - 1) * 100
        return {"total_count": len(items), field: items[start:start + 100]}

    def test_org_review(self):
        sync.check_merge("merged")

    def test_required_review_and_workflow_on_second_pages(self):
        # 将指定 App 和最后一个必需工作流分别放在第 101 条。
        self.checks[-1:-1] = [dict(self.checks[0], id=i, name=f"extra-{i}")
                               for i in range(100, 201 - len(self.checks))]
        self.runs[-1:-1] = [dict(self.runs[0], id=i, path=f"other-{i}") for i in range(100, 199)]
        self.assertEqual((len(self.checks), len(self.runs)), (101, 101))
        sync.check_merge("merged")
        for items in (self.checks, self.runs):
            with self.subTest(items=items[-1]["id"]), patch.dict(items[-1], {"id": items[0]["id"]}):
                with self.assertRaisesRegex(RuntimeError, "重复"):
                    sync.check_merge("merged")

    def test_second_page_failure_prevents_sync(self):
        self.checks.extend(dict(self.checks[0], id=i, name=f"extra-{i}")
                           for i in range(100, 201 - len(self.checks)))
        self.checks[100]["conclusion"] = "failure"
        with self.assertRaisesRegex(RuntimeError, "失败"):
            sync.check_merge("merged")

    def test_incomplete_or_changed_page_rejected(self):
        for field in ("workflow_runs", "check_runs"):
            first = {"total_count": 101, field: [{"id": i} for i in range(1, 101)]}
            for second in ({"total_count": 101, field: []},
                           {"total_count": 102, field: [{"id": 101}]},
                           {"total_count": 101, field: [{}]},
                           {"message": "unavailable"}):
                with self.subTest(field=field, page=second), patch.object(sync, "api", side_effect=[first, second]):
                    with self.assertRaises(RuntimeError):
                        sync.paged_records("test?head_sha=commit", field)

    def test_wrong_head_or_app(self):
        for changed in ({"app": {"id": 99}}, {"head_sha": "other"}, {"conclusion": "failure"}):
            with patch.dict(self.checks[-1], changed), self.assertRaises(RuntimeError):
                sync.check_merge("merged")

    def test_missing_or_skipped_ci(self):
        for changed in ({"conclusion": "skipped"}, {"status": "queued", "started_at": None},
                        {"check_suite": {"id": 99}}, {"app": {"id": 97}}):
            with patch.dict(self.checks[0], changed), self.assertRaises(RuntimeError):
                sync.check_merge("merged")

    def test_different_pull_request(self):
        for change in ({"pull_requests": [{"number": 6}]}, {"display_title": "other"},
                       {"head_repository": None}, {"event": "push"}, {"conclusion": "failure"}):
            with patch.dict(self.runs[0], change), self.assertRaises(RuntimeError):
                sync.check_merge("merged")

    def test_merge_must_belong_to_pr(self):
        self.pr["merge_commit_sha"] = "wrong"
        with self.assertRaises(RuntimeError):
            sync.check_merge("merged")


class PersonalReviewTests(unittest.TestCase):
    def setUp(self):
        self.pr = {
            "number": 38, "state": "open", "draft": False, "created_at": "2026-01-01",
            "head": {"sha": "target", "ref": "main", "repo": {"id": sync.IDS[sync.SOURCE]}},
            "base": {"sha": "current", "ref": "main", "repo": {"id": sync.IDS[sync.DEST]}},
        }
        self.history = [self.pr]
        self.latest = dict(self.pr, mergeable_state="clean")
        self.posts = []
        self.review = dict(id=101, name="PR Agent - Review", head_sha="target", app={"id": sync.APP},
                           started_at="2026-01-02", pull_requests=[], status="completed", conclusion="neutral")
        self.checks = [self.review]
        self.enterContext(patch.object(sync, "api", side_effect=self.api))
        self.sleep = self.enterContext(patch.object(sync.time, "sleep"))

    def api(self, repo, path, *, pages=False, payload=None):
        self.assertEqual(repo, sync.DEST)
        if payload is not None:
            self.assertEqual(path, "pulls")
            self.posts.append(payload)
            return self.pr
        if path == "pulls?base=main&head=shiyi-work:main&state=all&per_page=100":
            self.assertTrue(pages)
            return self.history
        if path == "pulls/38":
            return self.latest
        root, _, page = path.partition("&page=")
        self.assertEqual(root, "commits/target/check-runs?filter=latest&per_page=100")
        start = (int(page or 1) - 1) * 100
        return {"total_count": len(self.checks), "check_runs": self.checks[start:start + 100]}

    def test_create_once_and_wait(self):
        self.history = [dict(self.pr, state="closed", head=dict(self.pr["head"], sha="older"))]
        self.checks = []
        self.sleep.side_effect = lambda _: self.checks.append(dict(self.review, conclusion="success"))
        sync.ensure_personal_review("current", "target")
        self.sleep.assert_called_once()
        self.assertEqual(len(self.posts), 1)
        self.assertEqual(self.posts[0]["head"], "shiyi-work:main")
        self.assertEqual(self.posts[0]["base"], "main")
        self.assertFalse(self.posts[0]["maintainer_can_modify"])

    def test_reuse_and_read_second_page(self):
        self.checks[:0] = [dict(self.review, id=i, name=f"other-{i}") for i in range(1, 101)]
        sync.ensure_personal_review("current", "target")
        self.assertFalse(self.posts)
        self.sleep.assert_not_called()
        self.checks.append(dict(self.review, id=102, status="queued", started_at=None))
        with self.assertRaisesRegex(RuntimeError, "不唯一"):
            sync.ensure_personal_review("current", "target")

    def test_closed_duplicate_or_changed_pr(self):
        for history in ([dict(self.pr, state="closed")], [self.pr, self.pr]):
            self.history = history
            with self.assertRaises(RuntimeError):
                sync.ensure_personal_review("current", "target")
        self.history = [self.pr]
        for change in ({"state": "closed"}, {"draft": True}, {"number": 99}, {"mergeable_state": "blocked"},
                       *({side: dict(self.pr[side], **edit)} for side in ("head", "base")
                         for edit in ({"repo": {"id": 1}}, {"ref": "feature"}, {"sha": "other"}))):
            with self.subTest(change=change), patch.dict(self.latest, change), self.assertRaises(RuntimeError):
                sync.ensure_personal_review("current", "target")
        self.assertFalse(self.posts)

    def test_missing_wrong_stale_or_pending_review(self):
        self.checks = []
        with self.assertRaisesRegex(RuntimeError, "未就绪"):
            sync.ensure_personal_review("current", "target")
        self.assertLessEqual(self.sleep.call_count, 12)
        self.checks = [self.review]
        for change in ({"app": {"id": 1}}, {"head_sha": "other"}, {"started_at": "2025-12-31"},
                       {"pull_requests": [{"number": 34}]}, {"status": "queued", "started_at": None},
                       {"conclusion": "skipped"}, {"conclusion": "failure"}):
            with self.subTest(change=change), patch.dict(self.review, change), self.assertRaises(RuntimeError):
                sync.ensure_personal_review("current", "target")
        self.assertFalse(self.posts)


class InstallationTests(unittest.TestCase):
    def setUp(self):
        import install_sync_review_agent as installer

        self.install = installer.install
        self.enterContext(patch.dict(installer.os.environ, {"GITHUB_ACTIONS": ""}))
        self.enterContext(patch.object(installer.subprocess, "check_output", return_value="shiyi-log"))
        self.enterContext(patch.object(installer, "git", side_effect=lambda *args: installer.MAIN
                                      if args[0] == "symbolic-ref" else "approved"))
        self.enterContext(patch.object(installer, "refs", return_value={installer.MAIN: "approved"}))
        self.sync = self.enterContext(patch.object(installer, "synchronize"))
        self.cmd = self.enterContext(patch.object(installer.subprocess, "run"))
        self.workflows = [{"path": ".github/workflows/" + name + ".yml", "state": "disabled_manually"}
                          for name in ("cla", "backend-ci", "release", "manager-ci", "security-scan")]
        self.enterContext(patch.object(installer, "api", side_effect=[
            {"total_count": len(self.workflows), "workflows": self.workflows},
            {"path": ".github/workflows/" + installer.WORKFLOW, "state": "disabled_manually"},
            {"state": "active"},
        ]))

    def test_only_enables_mirror(self):
        self.install()
        self.sync.assert_called_once_with(bootstrap=True)
        self.assertEqual([c.args[0][2:4] for c in self.cmd.call_args_list],
                         [["enable", "sync-shiyi-work-main.yml"], ["run", "sync-shiyi-work-main.yml"]])

    def test_personal_release_is_not_active(self):
        self.workflows[2]["state"] = "active"
        with self.assertRaises(RuntimeError):
            self.install()
        self.sync.assert_not_called()
        self.cmd.assert_not_called()
