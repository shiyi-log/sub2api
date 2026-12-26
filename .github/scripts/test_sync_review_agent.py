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
