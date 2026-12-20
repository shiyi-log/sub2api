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
        self.checks = [self.review]
        self.pulls = [self.pr]
        self.created = 0

    @staticmethod
    def commit(message: str, remote: str) -> str:
        sync.run("git", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-qm", message)
        sync.run("git", "push", "-q", remote, f"HEAD:{sync.BRANCH}")
        return sync.run("git", "rev-parse", "HEAD")

    def github(self, path, *args):
        if path.startswith("pulls?"):
            self.assertEqual(args, ("--paginate", "--slurp"))
            return [self.pulls[:100], self.pulls[100:]]
        if path == "pulls":
            self.assertEqual(args[:2], ("--method", "POST"))
            self.assertIn("head=shiyi-work:main", args)
            self.assertIn("base=main", args)
            self.created += 1
            self.pulls.append(self.pr)
            return self.pr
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

    def test_create_once_then_wait_for_agent(self) -> None:
        self.pulls.clear()
        self.checks.clear()
        sync.sync()
        sync.sync()
        self.assertEqual(self.created, 1)
        self.assertEqual(sync.remote_tip("origin"), self.current)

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
                self.checks = [self.review | change]
                sync.sync()
                self.assertEqual(sync.remote_tip("origin"), self.current)
        self.checks = [self.review | {"conclusion": "neutral"}]
        sync.sync()
        self.assertEqual(sync.remote_tip("origin"), self.target)
        self.assertEqual(self.created, 0)

    def test_later_pages_and_duplicate_checks(self) -> None:
        closed = self.pr | {"state": "closed", "head": self.pr["head"] | {"sha": "old"}}
        self.pulls = [closed] * 100 + [self.pr | {"state": "closed"}]
        sync.sync()
        self.assertEqual(self.created, 0)
        self.pulls.append(self.pr)
        self.checks = [self.review | {"id": i, "name": f"test-{i}"} for i in range(100)] + [self.review]
        self.checks.append(self.checks[0])
        sync.sync()
        self.assertEqual(sync.remote_tip("origin"), self.current)
        self.checks.pop()
        sync.sync()
        self.assertEqual(sync.remote_tip("origin"), self.target)
        self.assertEqual(self.created, 0)

    def test_noop_when_personal_contains_organization(self) -> None:
        sync.run("git", "switch", "-q", "--detach", self.target)
        self.commit("equal", "origin")
        sync.run("git", "push", "-q", sync.SOURCE, f"HEAD:{sync.BRANCH}")
        sync.sync()
        ahead = self.commit("ahead", "origin")
        sync.sync()
        self.api.assert_not_called()
        self.assertEqual(sync.remote_tip("origin"), ahead)

    def test_divergence_creates_pr_without_merge(self) -> None:
        self.pulls.clear()
        ahead = self.commit("diverged", "origin")
        sync.sync()
        sync.sync()
        self.assertEqual(self.created, 1)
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
        self.assertEqual(self.created, 0)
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
