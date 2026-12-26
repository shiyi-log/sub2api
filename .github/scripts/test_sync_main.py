"""以独立本地仓库演练镜像，不接触 GitHub 或开发者工作树。"""

import os
import tempfile
import unittest
from contextlib import chdir
from pathlib import Path
from unittest.mock import patch

import sync_main as sync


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
                self.checks.append(dict(name=name, head_sha="commit", started_at="2026-01-02",
                                        app={"id": sync.ACTIONS}, check_suite={"id": suite},
                                        conclusion="success", status="completed"))
        self.checks.append(dict(name="PR Agent - Review", head_sha="commit", started_at="2026-01-02",
                                app={"id": sync.APP}, conclusion="success", status="completed"))
        self.enterContext(patch.object(sync, "api", side_effect=self.api))

    def api(self, repo, path, **kwargs):
        self.assertEqual(sync.SOURCE, repo)
        if path == "commits/merged/pulls?per_page=100":
            return [self.pr]
        if path.startswith("commits/commit/check-runs?"):
            return {"total_count": len(self.checks), "check_runs": self.checks}
        if path.startswith("actions/runs?"):
            return {"total_count": len(self.runs), "workflow_runs": self.runs}
        self.fail(path)

    def test_org_review(self):
        sync.check_merge("merged")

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


class MirrorTests(unittest.TestCase):
    def setUp(self):
        root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.enterContext(chdir(root))
        self.enterContext(patch.dict(os.environ, {
            "GITHUB_REPOSITORY": sync.DEST, "GITHUB_EVENT_NAME": "schedule", "GITHUB_REF": sync.MAIN,
            "GIT_AUTHOR_NAME": "test", "GIT_AUTHOR_EMAIL": "test@example.invalid",
            "GIT_COMMITTER_NAME": "test", "GIT_COMMITTER_EMAIL": "test@example.invalid",
            "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.devnull,
        }))
        self.urls = {repo: str(root / repo.split("/")[0]) for repo in sync.IDS}
        self.enterContext(patch.object(sync, "url", side_effect=self.urls.__getitem__))
        self.enterContext(patch.object(sync, "api", side_effect=self.api))
        self.check = self.enterContext(patch.object(sync, "check_merge"))
        self.release = self.enterContext(patch.object(sync, "mirror_release"))
        for path in self.urls.values():
            sync.git("init", "--bare", "-q", "-b", "main", path)
        sync.git("init", "-q", "-b", "main", "work")
        self.enterContext(chdir("work"))
        self.start = self.commit("first")
        for path in self.urls.values():
            sync.git("push", "-q", path, "main")
        os.environ["GITHUB_SHA"] = self.start
        self.releases = []

    def commit(self, msg):
        sync.git("commit", "-q", "--allow-empty", "-m", msg)
        return sync.git("rev-parse", "HEAD")

    def api(self, repo, path, **kwargs):
        if not path:
            return {"id": sync.IDS[repo], "full_name": repo, "default_branch": "main"}
        self.assertEqual(repo, sync.SOURCE)
        self.assertEqual(path, "releases?per_page=100")
        return self.releases

    def advance(self):
        target = self.commit("release")
        sync.git("tag", "-a", "gateway-v1", "-m", "annotated")
        sync.git("tag", "simple")
        sync.git("push", "-q", self.urls[sync.SOURCE], "main", "--tags")
        sync.git("switch", "-q", "--detach", self.start)
        self.releases = [{"tag_name": "gateway-v1", "draft": False, "published_at": "2026-01-02"},
                         {"tag_name": "simple", "draft": True, "published_at": None}]
        return target

    def test_preserves_tag_object_releases_and_worktree(self):
        target = self.advance()
        sync.synchronize()
        self.check.assert_called_once_with(target)
        self.release.assert_called_once_with(self.releases[0])
        self.assertEqual(sync.refs(sync.SOURCE), sync.refs(sync.DEST))
        self.assertEqual(sync.git("rev-parse", "HEAD"), self.start)
        self.assertNotEqual(sync.refs(sync.DEST)["refs/tags/gateway-v1"], target)

    def test_divergence_is_not_overwritten(self):
        self.advance()
        other = self.commit("personal")
        os.environ["GITHUB_SHA"] = other
        sync.git("push", "-q", self.urls[sync.DEST], "HEAD:main")
        with self.assertRaises(sync.subprocess.CalledProcessError):
            sync.synchronize()
        self.assertEqual(sync.refs(sync.DEST), {sync.MAIN: other})
        self.release.assert_not_called()

    def test_conflict_stops_before_main(self):
        self.advance()
        sync.git("push", "-q", self.urls[sync.DEST], "HEAD:refs/tags/gateway-v1")
        with self.assertRaises(RuntimeError):
            sync.synchronize()
        self.assertEqual(sync.refs(sync.DEST)[sync.MAIN], self.start)
        self.release.assert_not_called()

    def test_release_after_main_already_matches(self):
        self.advance()
        sync.synchronize()
        self.release.reset_mock()
        sync.git("switch", "-q", "main")
        os.environ["GITHUB_SHA"] = sync.git("rev-parse", "HEAD")
        sync.synchronize()
        self.release.assert_called_once_with(self.releases[0])

    def test_catch_up_checks_intermediate_merges(self):
        middle = self.commit("intermediate")
        self.advance()
        self.check.side_effect = RuntimeError("intermediate CI failed")
        with self.assertRaises(RuntimeError):
            sync.synchronize()
        self.check.assert_called_once_with(middle)
        self.assertEqual(sync.refs(sync.DEST), {sync.MAIN: self.start})
        self.release.assert_not_called()

    def test_bootstrap_leaves_tags_and_releases_for_workflow(self):
        target = self.advance()
        sync.git("switch", "-q", "main")
        with patch.dict(os.environ, {"GITHUB_ACTIONS": ""}):
            sync.synchronize(bootstrap=True)
        self.assertEqual(sync.refs(sync.DEST), {sync.MAIN: target})
        self.release.assert_not_called()

    def test_bootstrap_cannot_run_in_actions(self):
        with patch.dict(os.environ, {"GITHUB_ACTIONS": "true"}), self.assertRaises(RuntimeError):
            sync.synchronize(bootstrap=True)

    def test_wrong_repo_and_stale_job(self):
        for key in ("GITHUB_REPOSITORY", "GITHUB_SHA", "GITHUB_EVENT_NAME", "GITHUB_REF"):
            with patch.dict(os.environ, {key: "wrong"}), self.assertRaises(RuntimeError):
                sync.synchronize()
