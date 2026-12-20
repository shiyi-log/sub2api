"""以临时 Git 仓库验证分支历史，GitHub API 只使用本地模拟数据。"""

import io
import os
import tempfile
import unittest
from contextlib import chdir, redirect_stdout
from pathlib import Path
from unittest.mock import patch

import sync_main as sync


class MainSyncTests(unittest.TestCase):
    def setUp(self) -> None:
        root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.enterContext(chdir(root))
        self.enterContext(redirect_stdout(io.StringIO()))
        self.enterContext(
            patch.dict(
                os.environ,
                {
                    "GITHUB_REPOSITORY": sync.PERSONAL,
                    "GITHUB_REF": sync.BRANCH,
                    "GIT_AUTHOR_NAME": "test",
                    "GIT_AUTHOR_EMAIL": "test@example.invalid",
                    "GIT_COMMITTER_NAME": "test",
                    "GIT_COMMITTER_EMAIL": "test@example.invalid",
                },
            )
        )
        self.enterContext(patch.object(sync, "SOURCE", str(root / "org.git")))
        self.api = self.enterContext(patch.object(sync, "api", side_effect=self.github))
        for name in ("personal.git", "org.git"):
            sync.run("git", "init", "--bare", "-q", "-b", "main", name)
        sync.run("git", "init", "-q", "-b", "main", "work")
        self.enterContext(chdir(root / "work"))
        sync.run("git", "remote", "add", "origin", str(root / "personal.git"))
        self.current = self.commit("base", "origin")
        self.target = self.commit("upstream", sync.SOURCE)
        sync.run("git", "switch", "-q", "--detach", self.current)
        self.pr = {
            "number": 42,
            "title": "审查任务 42",
            "created_at": "2026-12-01T10:00:00Z",
            "state": "open",
            "draft": False,
            "mergeable_state": "clean",
            "head": {"repo": {"full_name": sync.UPSTREAM}, "sha": self.target, "ref": "main"},
            "base": {"sha": self.current, "ref": "main"},
        }
        self.review = {
            "id": 500,
            "name": sync.REVIEW_NAME,
            "app": {"id": sync.REVIEW_APP},
            "head_sha": self.target,
            "status": "completed",
            "conclusion": "success",
        }
        self.runs = [
            {
                "event": "pull_request",
                "repository": {"full_name": sync.PERSONAL},
                "head_repository": {"full_name": sync.UPSTREAM},
                "head_branch": "main",
                "head_sha": self.target,
                "path": path,
                "created_at": self.pr["created_at"],
                "display_title": self.pr["title"],
                "pull_requests": [],
                "id": i + 1,
                "check_suite_id": 100 + i,
                "status": "completed",
                "conclusion": "success",
            }
            for i, path in enumerate(sync.CI_JOBS)
        ]
        self.ci = []
        for item in self.runs:
            for name in sorted(sync.CI_JOBS[item["path"]]):
                self.ci.append(
                    self.review
                    | {
                        "id": len(self.ci) + 1000,
                        "name": name,
                        "app": {"id": sync.ACTIONS_APP},
                        "check_suite": {"id": item["check_suite_id"]},
                    }
                )
        self.checks = [self.review, *self.ci]
        self.pulls = [self.pr]
        self.output = root / "output"
        self.signal = root / "sync-review.txt"
        self.enterContext(
            patch.dict(
                os.environ,
                {
                    "GITHUB_EVENT_NAME": "schedule",
                    "GITHUB_RUN_ATTEMPT": "1",
                    "GITHUB_SHA": self.current,
                    "RUNNER_TEMP": str(root),
                    "GITHUB_OUTPUT": str(self.output),
                },
            )
        )

    @staticmethod
    def commit(message: str, remote: str) -> str:
        sync.run("git", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-qm", message)
        sync.run("git", "push", "-q", remote, f"HEAD:{sync.BRANCH}")
        return sync.run("git", "rev-parse", "HEAD")

    def github(self, path, *args):
        if path.startswith("pulls?"):
            self.assertEqual(args, ("--paginate", "--slurp"))
            return [self.pulls[:100], self.pulls[100:]]
        if path.startswith(f"actions/runs?event=pull_request&head_sha={self.target}&"):
            self.assertEqual(args, ("--paginate", "--slurp"))
            return [{"total_count": len(self.runs), "workflow_runs": self.runs}]
        if path.startswith(f"commits/{self.target}/check-runs?"):
            self.assertEqual(args, ("--paginate", "--slurp"))
            return [
                {"total_count": len(self.checks), "check_runs": self.checks[i : i + 100]}
                for i in range(0, len(self.checks) or 1, 100)
            ]
        self.assertFalse(args)
        if path == "pulls/42":
            return self.pr
        self.fail(f"意外的 GitHub 操作 {path}")

    def test_only_original_schedule_emits_signal(self) -> None:
        self.pulls.clear()
        for change in (
            {"GITHUB_EVENT_NAME": "workflow_dispatch"},
            {"GITHUB_EVENT_NAME": "check_run"},
            {"GITHUB_EVENT_NAME": "workflow_run"},
            {"GITHUB_RUN_ATTEMPT": "2"},
            {"GITHUB_SHA": self.target},
        ):
            with self.subTest(change=change), patch.dict(os.environ, change):
                sync.sync()
                self.assertFalse(self.output.exists())
                self.assertFalse(self.signal.exists())
        sync.sync()
        self.assertEqual(self.output.read_text().strip(), f"target={self.target}")
        self.assertEqual(self.signal.read_text().splitlines(), [self.current, self.target])
        self.assertEqual(sync.remote_tip("origin"), self.current)

    def test_missing_or_skipped_ci_must_wait(self) -> None:
        for checks in (
            [],
            [self.review],
            [self.review, *self.ci[1:]],
            [self.review, *self.ci[1:], self.ci[0] | {"conclusion": "skipped"}],
            [self.review, *self.ci[1:], self.ci[0] | {"app": {"id": 1}}],
        ):
            self.checks = checks
            sync.sync()
            self.assertFalse(self.signal.exists())
            self.assertEqual(sync.remote_tip("origin"), self.current)

    def test_ci_identity_and_latest_run(self) -> None:
        for change in (
            {"pull_requests": [{"number": 99}]},
            {"event": "push"},
            {"display_title": "other"},
            {"created_at": "2025-01-01T00:00:00Z"},
            {"check_suite_id": 999},
            {"head_repository": {"full_name": "unexpected/repo"}},
            {"head_branch": "other"},
            {"head_sha": self.current},
            {"status": "in_progress"},
            {"conclusion": "action_required"},
        ):
            with self.subTest(change=change), patch.dict(self.runs[0], change):
                self.assertFalse(sync.reviewed(self.target, self.pr))
        self.runs.append(self.runs[0] | {"id": 9000, "conclusion": "action_required"})
        self.assertFalse(sync.reviewed(self.target, self.pr))
        self.runs.pop()
        self.runs[0].update(pull_requests=[{"number": 42}], display_title="renamed")
        self.assertTrue(sync.reviewed(self.target, self.pr))

    def test_only_reviewed_head_fast_forwards(self) -> None:
        for change in (
            {"status": "in_progress"},
            {"conclusion": "failure"},
            {"conclusion": "skipped"},
            {"app": {"id": 1}},
            {"name": "other"},
            {"head_sha": self.current},
        ):
            with self.subTest(change=change):
                self.checks = [self.review | change, *self.ci]
                sync.sync()
                self.assertEqual(sync.remote_tip("origin"), self.current)
        self.checks = [self.review | {"conclusion": "neutral"}, *self.ci]
        sync.sync()
        self.assertEqual(sync.remote_tip("origin"), self.target)
        self.assertFalse(self.signal.exists())

    def test_later_pages_and_duplicate_checks(self) -> None:
        closed = self.pr | {"state": "closed", "head": self.pr["head"] | {"sha": "old"}}
        self.pulls = [closed] * 100 + [self.pr | {"state": "closed"}]
        sync.sync()
        self.assertFalse(self.signal.exists())
        self.pulls.append(self.pr)
        self.checks = [self.review | {"id": i, "name": f"test-{i}"} for i in range(100)] + [
            self.review,
            *self.ci,
        ]
        self.checks.append(self.checks[0])
        sync.sync()
        self.assertEqual(sync.remote_tip("origin"), self.current)
        self.checks.pop()
        sync.sync()
        self.assertEqual(sync.remote_tip("origin"), self.target)
        self.assertFalse(self.signal.exists())

    def test_noop_when_personal_contains_organization(self) -> None:
        sync.run("git", "switch", "-q", "--detach", self.target)
        self.commit("equal", "origin")
        sync.run("git", "push", "-q", sync.SOURCE, f"HEAD:{sync.BRANCH}")
        sync.sync()
        ahead = self.commit("ahead", "origin")
        sync.sync()
        self.api.assert_not_called()
        self.assertEqual(sync.remote_tip("origin"), ahead)

    def test_divergence_requests_review_without_merge(self) -> None:
        self.pulls.clear()
        ahead = self.commit("diverged", "origin")
        with patch.dict(os.environ, {"GITHUB_SHA": ahead}):
            sync.sync()
        self.assertEqual(self.signal.read_text().splitlines(), [ahead, self.target])
        self.pulls.append(self.pr)
        sync.sync()
        self.assertEqual(sync.remote_tip("origin"), ahead)

    def test_review_and_ci_boundaries(self) -> None:
        for change in (
            {"draft": True},
            {"state": "closed"},
            {"mergeable_state": "blocked"},
            {"base": {"ref": "main", "sha": "changed"}},
        ):
            with self.subTest(change=change):
                self.pulls = [self.pr | change]
                with patch.object(self, "pr", self.pulls[0]):
                    sync.sync()
                self.assertEqual(sync.remote_tip("origin"), self.current)
        self.assertFalse(self.signal.exists())
        self.pulls = [self.pr]
        self.checks.append(self.review | {"id": 501, "name": "test", "conclusion": "failure"})
        sync.sync()
        self.assertEqual(sync.remote_tip("origin"), self.current)

    def test_branch_moved_while_checking(self) -> None:
        for remote in ("origin", sync.SOURCE):
            with (
                self.subTest(remote=remote),
                patch.object(
                    sync,
                    "remote_tip",
                    side_effect=lambda name, moved=remote: "changed" if name == moved else self.target,
                ),
            ):
                sync.sync()
            self.assertEqual(sync.remote_tip("origin"), self.current)

    def test_other_repositories_are_not_modified(self) -> None:
        with patch.dict(os.environ, {"GITHUB_REPOSITORY": sync.UPSTREAM}), self.assertRaises(SystemExit):
            sync.sync()
        self.api.assert_not_called()
