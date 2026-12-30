"""Offline release wiring checks. Only guards and local Git operations run."""
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

import yaml


ACTION = Path(__file__).resolve().parent
STEPS = yaml.safe_load((ACTION / "action.yml").read_text())["runs"]["steps"]
RELEASE = yaml.safe_load((ACTION.parents[1] / "workflows/release.yml").read_text())
TRANSFER = yaml.safe_load((ACTION.parents[1] / "workflows/transfer-artifacts.yml").read_text())


class WorkflowTests(unittest.TestCase):
    def test_preflight_before_oidc(self):
        guard = STEPS[0]
        self.assertEqual(guard["shell"], "bash")
        self.assertNotIn("if", guard)
        self.assertEqual(guard["env"], {"BUCKET": "${{ inputs.bucket }}", "REGION": "${{ inputs.region }}",
                                        "ROLE": "${{ inputs.role-arn }}"})
        trusted = {
            "GITHUB_REPOSITORY": "shiyi-work/sub2api", "GITHUB_REPOSITORY_ID": "1503367311",
            "GITHUB_EVENT_NAME": "workflow_dispatch", "GITHUB_REF": "refs/heads/main",
            "BUCKET": "shiyi-work-repos-apse1", "REGION": "ap-southeast-1",
            "ROLE": "fixture", "ACTIONS_ID_TOKEN_REQUEST_URL": "https://example.invalid/", "PATH": "",
        }

        def accepted(**changes):
            # Never inherit runner credentials or execute any setup/transfer steps.
            result = subprocess.run(["/bin/bash", "--noprofile", "--norc", "-c", guard["run"]],
                                    env=trusted | changes, capture_output=True, timeout=5)
            return result.returncode == 0

        self.assertTrue(accepted())
        self.assertTrue(accepted(GITHUB_EVENT_NAME="push", GITHUB_REF="refs/tags/v1.2.3"))
        for key, value in [
            ("GITHUB_REPOSITORY", "shiyi-log/sub2api"), ("GITHUB_REPOSITORY", "shiyi-work/other"),
            ("GITHUB_REPOSITORY_ID", "42"), ("GITHUB_EVENT_NAME", "pull_request"),
            ("GITHUB_REF", "refs/heads/dev"), ("GITHUB_REF", "refs/tags/gateway-v1"),
            ("BUCKET", "old-bucket"), ("REGION", "us-east-1"), ("ROLE", ""),
            ("ACTIONS_ID_TOKEN_REQUEST_URL", ""),
        ]:
            with self.subTest(key=key, value=value):
                self.assertFalse(accepted(**{key: value}))

    def test_oidc_credentials_scoped_to_transfer(self):
        self.assertEqual([step.get("id") for step in STEPS], [None, "deps", "oidc", "transfer", None])
        self.assertIn("--require-hashes", STEPS[1]["run"])
        self.assertIn('"$GITHUB_ACTION_PATH/requirements.txt"', STEPS[1]["run"])
        oidc = next(step for step in STEPS if step.get("id") == "oidc")
        self.assertRegex(oidc["uses"], "^aws-actions/configure-aws-credentials@[0-9a-f]{40}$")
        self.assertEqual(oidc["with"]["role-to-assume"], "${{ inputs.role-arn }}")
        self.assertIs(oidc["with"]["output-env-credentials"], False)
        self.assertIs(oidc["with"]["output-credentials"], True)
        users = [step.get("id") for step in STEPS if "steps.oidc.outputs." in str(step)]
        self.assertEqual(users, ["transfer"])
        transfer = next(step for step in STEPS if step.get("id") == "transfer")
        self.assertEqual(transfer["env"]["AWS_EC2_METADATA_DISABLED"], "true")
        self.assertEqual(transfer["run"], 'python -I "$GITHUB_ACTION_PATH/handoff.py" relay')
        self.assertEqual(transfer["env"]["HANDOFF_DIR"], "${{ runner.temp }}/handoff")
        self.assertEqual(transfer["env"]["AWS_IGNORE_CONFIGURED_ENDPOINT_URLS"], "true")
        self.assertTrue({"GITHUB_SHA", "RELEASE_SHA", "HANDOFF_BINDINGS"}.isdisjoint(transfer["env"]))
        self.assertEqual(transfer["env"]["AWS_SESSION_TOKEN"], "${{ steps.oidc.outputs.aws-session-token }}")

    def test_only_isolated_transfer_has_oidc(self):
        jobs = RELEASE["jobs"]
        for workflow in (RELEASE, TRANSFER):
            self.assertEqual(workflow["permissions"], {"contents": "read"})
        callers = {"transfer-frontend", "transfer-binaries", "transfer-report"}
        self.assertEqual({k for k, j in jobs.items() if j.get("uses") == "./.github/workflows/transfer-artifacts.yml"},
                         callers)
        for name, job in jobs.items():
            if name in callers:
                self.assertEqual(job["permissions"], {"contents": "read", "id-token": "write"})
                self.assertNotIn("steps", job)
                self.assertNotIn("secrets", job)
            else:
                expected = {"contents": "write", "packages": "write"} if name == "release" else {"contents": "read"}
                self.assertEqual(job["permissions"], expected)
                self.assertNotIn("aws-actions/", str(job))
                self.assertNotIn("S3_ARTIFACT_", str(job))
        triggers = TRANSFER.get("on", TRANSFER.get(True))  # PyYAML treats "on" as a boolean.
        self.assertEqual(set(triggers), {"workflow_call"})
        self.assertEqual(set(TRANSFER["jobs"]), {"transfer"})
        job = TRANSFER["jobs"]["transfer"]
        self.assertEqual(job["permissions"], {"contents": "read", "id-token": "write"})
        self.assertEqual(job["if"], "${{ github.repository == 'shiyi-work/sub2api' && "
                         "github.repository_id == '1503367311' && "
                         "(github.event_name == 'push' || github.event_name == 'workflow_dispatch') && "
                         "(github.ref == 'refs/heads/main' || startsWith(github.ref, 'refs/tags/v')) }}")
        self.assertEqual(job["runs-on"], "ubuntu-latest")
        self.assertNotIn("secrets.", str(job))
        checkout, setup, plan, download, relay, forward = job["steps"]
        for step, action in ((checkout, "checkout"), (setup, "setup-python"), (download, "download-artifact"),
                             (forward, "upload-artifact")):
            self.assertRegex(step["uses"], "^actions/" + action + "@[0-9a-f]{40}$")
        self.assertEqual(checkout["with"], {"ref": "${{ github.sha }}", "persist-credentials": False,
                                            "sparse-checkout": "/.github/actions/s3-artifact/",
                                            "sparse-checkout-cone-mode": False})
        self.assertEqual(plan["id"], "plan")
        self.assertEqual(plan["run"], "python -I .github/actions/s3-artifact/handoff.py plan")
        self.assertEqual(download["with"], {"artifact-ids": "${{ steps.plan.outputs.ids }}",
                                            "path": "${{ runner.temp }}/handoff", "merge-multiple": True})
        self.assertEqual(relay["uses"], "./.github/actions/s3-artifact")
        self.assertNotIn("if", relay)
        self.assertEqual(relay["with"], {"bucket": "${{ vars.S3_ARTIFACT_BUCKET }}",
                                         "region": "${{ vars.S3_ARTIFACT_REGION }}",
                                         "role-arn": "${{ vars.S3_ARTIFACT_ROLE_ARN }}"})
        self.assertEqual(forward["if"], "${{ inputs.kind != 'report' }}")
        self.assertEqual(forward["id"], "forward")
        self.assertEqual(forward["with"]["path"], "${{ runner.temp }}/handoff/*.zip")
        self.assertEqual(forward["with"]["retention-days"], 1)
        self.assertEqual(forward["with"]["if-no-files-found"], "error")
        self.assertEqual(job["outputs"]["readback"], "${{ steps.forward.outputs.artifact-id }}")
        self.assertEqual(triggers["workflow_call"]["outputs"]["readback"]["value"],
                         "${{ jobs.transfer.outputs.readback }}")
        self.assertEqual(job["env"], {
            "HANDOFF_KIND": "${{ inputs.kind }}", "HANDOFF_BINDINGS": "${{ inputs.bindings }}",
            "HANDOFF_MATRIX": "${{ inputs.targets }}", "RELEASE_SHA": "${{ inputs.source }}",
            "RELEASE_VERSION": "${{ inputs.version }}", "SIMPLE_RELEASE": "${{ inputs.simple }}",
            "DRY_RUN": "${{ inputs.dry }}"})

    def test_producer_digest_and_one_day_handoffs(self):
        jobs = RELEASE["jobs"]
        targets = ["linux-amd64", "linux-arm64", "darwin-amd64", "darwin-arm64", "windows-amd64"]
        for kind, producer, label in (
            ("frontend", "build-frontend", "frontend-dist"),
            ("binaries", "build-binaries", "release-binary-${{ matrix.goos }}-${{ matrix.goarch }}"),
            ("report", "release", "release-dry-run-report"),
        ):
            job, caller = jobs[producer], jobs["transfer-" + kind]
            self.assertEqual(job["env"]["RELEASE_SHA"], "${{ needs.prepare.outputs.sha }}")
            self.assertCountEqual(caller["needs"], ["prepare", producer])
            self.assertEqual(caller["with"]["kind"], kind)
            self.assertEqual(caller["with"]["bindings"], "${{ toJSON(needs." + producer + ".outputs) }}")
            for field, output in (("source", "sha"), ("version", "version"), ("targets", "matrix"),
                                  ("simple", "simple"), ("dry", "dry_run")):
                self.assertEqual(caller["with"][field], "${{ needs.prepare.outputs." + output + " }}")
            steps = job["steps"]
            checkout = next(x for x in steps if x.get("with", {}).get("path") == ".artifact-tool")
            self.assertEqual(checkout["with"]["ref"], "${{ github.sha }}")
            self.assertFalse(checkout["with"]["persist-credentials"])
            self.assertIn("/.github/actions/s3-artifact/", checkout["with"]["sparse-checkout"])
            if producer != "build-frontend":
                self.assertIn("/sub2api/.github/release-tools/", checkout["with"]["sparse-checkout"])
                install = next(x for x in steps if "cp .artifact-tool/sub2api/.github/release-tools/" in x.get("run", ""))
                self.assertLess(steps.index(checkout), steps.index(install))
            pack, send, bind = [s for s in steps if s.get("id") in ("pack", "send", "bind")]
            self.assertLess(steps.index(checkout), steps.index(pack))
            self.assertEqual(pack["run"], "python3 -I .artifact-tool/.github/actions/s3-artifact/transfer.py pack")
            self.assertEqual(pack["env"]["ARTIFACT_NAME"], label)
            self.assertRegex(send["uses"], "^actions/upload-artifact@[0-9a-f]{40}$")
            self.assertEqual(send["with"]["path"], "${{ runner.temp }}/outgoing/" + label + ".zip")
            self.assertEqual(send["with"]["path"], pack["env"]["ARTIFACT_ARCHIVE"])
            self.assertEqual(send["with"]["retention-days"], 1)
            self.assertEqual(send["with"]["if-no-files-found"], "error")
            self.assertEqual(bind["env"], {"LABEL": label, "ID": "${{ steps.send.outputs.artifact-id }}",
                                           "DIGEST": "${{ steps.pack.outputs.digest }}"})
            self.assertIn('echo "$LABEL=$ID:$DIGEST:$RELEASE_SHA:$GITHUB_SHA" >> "$GITHUB_OUTPUT"', bind["run"])
            labels = ["release-binary-" + t for t in targets] if kind == "binaries" else [label]
            self.assertEqual(job["outputs"], {key: "${{ steps.bind.outputs['" + key + "'] }}" for key in labels})
            if kind == "report":
                self.assertEqual(caller["if"], "${{ needs.prepare.outputs.dry_run == 'true' }}")
                for step in (pack, send, bind):
                    self.assertEqual(step["if"], "${{ env.DRY_RUN == 'true' }}")

    def test_consumers_use_exact_readback_id_and_original_digests(self):
        for kind, producer, consumer in (("frontend", "build-frontend", "build-binaries"),
                                         ("binaries", "build-binaries", "release")):
            job = RELEASE["jobs"][consumer]
            self.assertCountEqual(job["needs"], ["prepare", producer, "transfer-" + kind])
            steps = job["steps"]
            index, = [i for i, s in enumerate(steps) if s.get("uses", "").startswith("actions/download-artifact@")]
            guard, download, unpack = steps[index - 1:index + 2]
            readback = "${{ needs.transfer-" + kind + ".outputs.readback }}"
            self.assertEqual(guard["env"]["ID"], readback)
            self.assertEqual(guard["run"], '[[ "$ID" =~ ^[1-9][0-9]*$ ]]')
            self.assertRegex(download["uses"], "^actions/download-artifact@[0-9a-f]{40}$")
            self.assertEqual(download["with"], {"artifact-ids": readback, "path": "${{ runner.temp }}/received",
                                                "merge-multiple": True})
            self.assertEqual(unpack["run"], "python3 -I .artifact-tool/.github/actions/s3-artifact/handoff.py unpack")
            self.assertEqual(unpack["env"]["HANDOFF_DIR"], download["with"]["path"])
            self.assertEqual(unpack["env"]["HANDOFF_KIND"], kind)
            target = "/backend/internal/web/dist" if kind == "frontend" else "/release-input"
            self.assertEqual(unpack["env"]["HANDOFF_DEST"], "${{ needs.prepare.outputs.source_dir }}" + target)
            self.assertEqual(unpack["env"]["HANDOFF_MATRIX"], "${{ needs.prepare.outputs.matrix }}")
            self.assertEqual(unpack["env"]["HANDOFF_BINDINGS"], "${{ toJSON(needs." + producer + ".outputs) }}")

    def test_mirror_rejected_before_checkout_and_oidc(self):
        prepare = RELEASE["jobs"]["prepare"]
        self.assertEqual(prepare["if"], "${{ github.repository == 'shiyi-work/sub2api' && "
                         "github.repository_id == '1503367311' }}")
        self.assertEqual(prepare["permissions"], {"contents": "read"})
        guard = prepare["steps"][0]
        self.assertNotIn("if", guard)
        for repo, rid, expected in (("shiyi-work/sub2api", "1503367311", True),
                                    ("shiyi-log/sub2api", "1305003794", False),
                                    ("shiyi-work/sub2api", "42", False)):
            with self.subTest(repo=repo, rid=rid):
                result = subprocess.run(["/bin/bash", "-c", guard["run"]], capture_output=True, timeout=5,
                                        env={"GITHUB_REPOSITORY": repo, "GITHUB_REPOSITORY_ID": rid,
                                             "GITHUB_EVENT_NAME": "workflow_dispatch", "GITHUB_REF": "refs/heads/main"})
                self.assertEqual(result.returncode == 0, expected)
        for job in ("build-frontend", "build-binaries", "release"):
            config = RELEASE["jobs"][job]
            self.assertIn("prepare", config["needs"])
            self.assertNotIn("if", config)
            self.assertEqual(config["steps"][0]["with"]["ref"], "${{ needs.prepare.outputs.sha }}")

    def test_manual_targets_must_be_pinned_to_main_history(self):
        prepare = RELEASE["jobs"]["prepare"]
        self.assertEqual(prepare["outputs"]["sha"], "${{ steps.trusted.outputs.sha }}")
        steps = prepare["steps"]
        guard = next(s for s in steps if s.get("id") == "trusted")
        self.assertEqual(steps[1]["with"]["fetch-depth"], 0)
        self.assertEqual(steps[1]["with"]["ref"], "${{ github.sha }}")
        self.assertEqual(steps[2], guard)
        checkouts = [x["with"]["ref"] for x in steps if x.get("uses", "").startswith("actions/checkout@")]
        self.assertEqual(checkouts, ["${{ github.sha }}", "${{ steps.trusted.outputs.sha }}"])
        folder = Path(self.enterContext(tempfile.TemporaryDirectory()))
        env = {"PATH": os.environ["PATH"], "HOME": os.environ["HOME"], "GIT_ALLOW_PROTOCOL": "",
               "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.devnull, "GITHUB_OUTPUT": str(folder / "out")}

        def git(*args):
            return subprocess.check_output(["git", "-c", "user.name=Test", "-c", "user.email=test@example.invalid",
                                            *args], env=env, cwd=folder, text=True).strip()

        git("init", "-q", "-b", "main")
        git("commit", "--allow-empty", "-qm", "release")
        tag = git("rev-parse", "HEAD")
        git("tag", "-a", "v1.0.0", "-m", "release")
        git("commit", "--allow-empty", "-qm", "reviewed")
        main = git("rev-parse", "HEAD")
        git("update-ref", "refs/remotes/origin/main", main)
        git("switch", "-qc", "unreviewed")
        git("commit", "--allow-empty", "-qm", "outside")
        other = git("rev-parse", "HEAD")
        git("tag", "v2.0.0")
        for ref, sha, target, dry, expected in [
            ("heads/main", main, "main", True, main), ("heads/main", main, tag, True, tag),
            ("heads/main", main, "v1.0.0", False, tag), ("tags/v1.0.0", tag, "v1.0.0", False, tag),
            ("heads/main", main, "unreviewed", True, None), ("heads/main", main, other, True, None),
            ("heads/main", main, "v2.0.0", False, None), ("heads/main", main, "main", False, None),
            ("tags/v2.0.0", other, "v2.0.0", False, None), ("tags/v1.0.0", main, "v1.0.0", True, None),
        ]:
            with self.subTest(ref=ref, target=target):
                (folder / "out").write_text("")
                result = subprocess.run(["/bin/bash", "-c", guard["run"]], cwd=folder, capture_output=True,
                                        timeout=5, env=env | {"GITHUB_SHA": sha, "GITHUB_REF": "refs/" + ref,
                                                             "REQUESTED_REF": target, "DRY_RUN": str(dry).lower()})
                self.assertEqual(result.returncode == 0, expected is not None, result.stderr)
                self.assertEqual((folder / "out").read_text(), f"sha={expected}\n" if expected else "")

    def test_manual_sample_only_on_authoritative_main(self):
        workflow = yaml.safe_load((ACTION.parents[1] / "workflows/verify-s3.yml").read_text())
        self.assertEqual(workflow.get("on", workflow.get(True)), {"workflow_dispatch": None})
        self.assertEqual(workflow["permissions"], {"contents": "read"})
        jobs = workflow["jobs"]
        self.assertEqual(set(jobs), {"sample", "relay", "verify"})
        self.assertEqual(jobs["sample"]["if"], "${{ github.repository == 'shiyi-work/sub2api' && "
                         "github.repository_id == '1503367311' && github.ref == 'refs/heads/main' }}")
        self.assertEqual(jobs["relay"]["uses"], "./.github/workflows/transfer-artifacts.yml")
        self.assertEqual(jobs["relay"]["with"]["bindings"], "${{ toJSON(needs.sample.outputs) }}")
        self.assertEqual(jobs["relay"]["with"]["source"], "${{ github.sha }}")
        self.assertEqual(jobs["sample"]["steps"][-1]["with"]["retention-days"], 1)
        for name in ("sample", "verify"):
            self.assertNotIn("permissions", jobs[name])
            self.assertIn("sub2api synthetic artifact", str(jobs[name]["steps"]))
            self.assertNotIn("secrets.", str(jobs[name]))
