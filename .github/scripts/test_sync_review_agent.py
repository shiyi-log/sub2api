"""本机建 PR 服务的事件、身份和分支边界。"""

import unittest
from datetime import UTC, datetime, timedelta
from unittest.mock import patch

import sync_review_agent as agent


class ReviewAgentTests(unittest.TestCase):
    def setUp(self) -> None:
        self.current = "1" * 40
        self.target = "2" * 40
        self.event = {
            "id": 42,
            "event": "schedule",
            "status": "completed",
            "conclusion": "success",
            "run_attempt": 1,
            "path": f".github/workflows/{agent.WORKFLOW}",
            "repository": {"full_name": agent.PERSONAL},
            "head_repository": {"full_name": agent.PERSONAL},
            "head_branch": "main",
            "head_sha": self.current,
            "updated_at": datetime.now(UTC).isoformat(),
        }
        self.artifact = {"name": f"sync-review-{self.current}-{self.target}", "expired": False}
        self.requests = []
        self.response = {"number": 76, "head": {"sha": self.target}, "base": {"sha": self.current}}
        self.enterContext(patch.object(agent, "api", side_effect=self.api))
        self.existing = self.enterContext(patch.object(agent, "sync_request", return_value=None))
        self.user = self.enterContext(patch.object(agent, "run", return_value="shiyi-log"))
        self.refs = {agent.PERSONAL: self.current, agent.UPSTREAM: self.target}
        self.enterContext(patch.object(agent, "tip", side_effect=self.refs.__getitem__))

    def api(self, path, *args):
        if path.startswith(f"actions/workflows/{agent.WORKFLOW}/runs?event=schedule&branch=main"):
            return {"workflow_runs": [self.event]}
        if path == "actions/runs/42/artifacts?per_page=100":
            return {"total_count": 1, "artifacts": [self.artifact]}
        if path == "pulls":
            self.requests.append(args)
            return self.response
        self.fail(f"不允许的操作 {path}")

    def test_only_after_matching_signal(self) -> None:
        agent.tick()
        self.assertEqual(len(self.requests), 1)
        args = self.requests[0]
        self.assertIn("head=shiyi-work:main", args)
        self.assertIn("base=main", args)
        self.assertIn("maintainer_can_modify=false", args)
        self.assertIn("/actions/runs/42", " ".join(args))
        for state in ("open", "closed"):
            self.existing.return_value = {"state": state}
            agent.tick()
        self.assertEqual(len(self.requests), 1)

    def test_reject_untrusted_event(self) -> None:
        old = (datetime.now(UTC) - timedelta(hours=2)).isoformat()
        for change in (
            {"event": "workflow_dispatch"},
            {"event": "workflow_run"},
            {"event": "check_run"},
            {"event": "push"},
            {"run_attempt": 2},
            {"status": "in_progress"},
            {"conclusion": "failure"},
            {"repository": {"full_name": "wrong/repo"}},
            {"head_repository": {"full_name": "other/repo"}},
            {"path": "different.yml"},
            {"head_branch": "test"},
            {"updated_at": old},
            {"head_sha": "3" * 40},
        ):
            with self.subTest(change=change), patch.dict(self.event, change):
                agent.tick()
        self.assertFalse(self.requests)

    def test_bad_artifact_and_stale_refs(self) -> None:
        for change in ({"expired": True}, {"name": "wrong"}, {"name": self.artifact["name"] + "1"}):
            with patch.dict(self.artifact, change):
                agent.tick()
        for key in self.refs:
            with patch.dict(self.refs, {key: "4" * 40}):
                agent.tick()
        self.assertFalse(self.requests)

    def test_post_race(self) -> None:
        self.response["head"]["sha"] = "3" * 40
        with self.assertRaisesRegex(SystemExit, "分支已变化"):
            agent.tick()

    def test_wrong_user(self) -> None:
        self.user.return_value = "another"
        with self.assertRaises(ValueError):
            agent.tick()
        self.assertFalse(self.requests)
