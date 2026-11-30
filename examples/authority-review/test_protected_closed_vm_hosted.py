"""Exercise hosted closed-VM provisioning against local trusted fixtures."""

from copy import deepcopy
import json
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

from protected_closed_vm import run_preparation, run_shadow
from protected_closed_vm_hosted import (
    WORKFLOW_PATH, provision_image, read_context, run_hosted, stage_worker_source, verify_review_context,
)
from protected_review import ReviewFailure
import test_protected_closed_vm as local


REVIEWER = "example/reviewer"
CANDIDATE = "https://github.com/example/source"
REF = "refs/heads/main"
GIT_REF = "refs/heads/integration"
REPOSITORY_ID = 55
WORKER = b"trusted worker fixture"
TOOLCHAIN_PIN = {"schemaVersion": 1, "goVersion": "go1.26.3",
                 "goArchiveSha256": "2" * 64, "goArchiveUrl": "https://go.dev/dl/fixture.tar.gz"}


def hosted_environment(revision):
    return {
        "GITHUB_EVENT_NAME": "workflow_dispatch",
        "GITHUB_REPOSITORY": REVIEWER,
        "GITHUB_REPOSITORY_ID": str(REPOSITORY_ID),
        "REVIEW_DEFAULT_BRANCH": "main",
        "GITHUB_REF": REF,
        "GITHUB_SHA": revision,
        "GITHUB_WORKFLOW_REF": f"{REVIEWER}/{WORKFLOW_PATH}@{REF}",
        "GITHUB_WORKFLOW_SHA": revision,
        "GITHUB_RUN_ID": "601",
        "GITHUB_RUN_ATTEMPT": "1",
    }


class RepositoryAPI:
    def __init__(self, revision):
        self.revision = revision
        self.protected = True
        self.default_branch = "main"
        self.reads = []
        self.run = None

    def get(self, route):
        self.reads.append(route)
        if route == "repos/" + REVIEWER:
            return {"id": REPOSITORY_ID, "full_name": REVIEWER, "default_branch": self.default_branch}
        if route == "repos/" + REVIEWER + "/branches/main":
            return {"name": "main", "protected": self.protected, "commit": {"sha": self.revision}}
        if self.run is not None and route == f"repos/{REVIEWER}/actions/runs/{self.run['id']}":
            return deepcopy(self.run)
        raise AssertionError("unexpected API route " + route)


class HostedContextTests(unittest.TestCase):
    def test_workflow_names_link_dispatch_to_the_shadow_bundle(self):
        template = (Path(__file__).resolve().parent / WORKFLOW_PATH).read_text(encoding="utf-8")
        self.assertIn("run-name: ${{ inputs.mode == 'prepare_only' && 'Closed VM preparation' || 'Closed VM shadow' }} · ${{ inputs.candidate_sha }}\n", template)
        self.assertIn("default: shadow", template)
        self.assertIn("CANDIDATE_SHA: ${{ inputs.candidate_sha }}\n", template)
        self.assertIn("'splash-closed-vm-preparation' || 'splash-closed-vm-shadow'", template)
        self.assertIn("actions: read", template)
        self.assertIn("persist-credentials: false\n", template)

    def test_only_fresh_dispatch_for_the_review_workflow(self):
        environment = hosted_environment("a" * 40)
        for key, invalid in (
            ("GITHUB_REF", "refs/heads/unprotected"),
            ("GITHUB_EVENT_NAME", "pull_request"),
            ("GITHUB_WORKFLOW_REF", f"{REVIEWER}/unrelated.yml@{REF}"),
            ("GITHUB_WORKFLOW_SHA", "b" * 40),
            ("GITHUB_RUN_ATTEMPT", "2"),
            ("GITHUB_REPOSITORY_ID", "0"),
        ):
            with self.subTest(key=key), self.assertRaisesRegex(ReviewFailure, "invalid_hosted_context"):
                read_context({**environment, key: invalid})
        accepted = read_context(environment)
        self.assertEqual(accepted["revision"], "a" * 40)
        self.assertEqual(accepted["run"], {"id": 601, "attempt": 1})

    def test_current_tip_repo_and_branch_protection_must_match(self):
        revision = "a" * 40
        context = read_context(hosted_environment(revision))
        api = RepositoryAPI(revision)
        verify_review_context(context, api)
        for attribute, invalid in (
            ("revision", "b" * 40), ("protected", False), ("default_branch", "other"),
        ):
            with self.subTest(attribute=attribute), patch.object(api, attribute, invalid):
                with self.assertRaisesRegex(ReviewFailure, "review_revision_mismatch"):
                    verify_review_context(context, api)

    def test_image_pull_requires_the_inspected_digest(self):
        with patch("protected_closed_vm_hosted.execute", side_effect=[b"", json.dumps([local.IMAGE]).encode()]) as docker:
            provision_image(local.IMAGE)
        self.assertEqual(docker.call_args_list[0].args[0], ["docker", "pull", "--platform", "linux/amd64", local.IMAGE])
        with patch("protected_closed_vm_hosted.execute", side_effect=[b"", b'[]']):
            with self.assertRaisesRegex(ReviewFailure, "worker_image_digest_mismatch"):
                provision_image(local.IMAGE)


class HostedShadowTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory(prefix="splash-hosted-shadow-tests-")
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.candidate = self.root / "candidate"
        self.reviewer = self.root / "reviewer"
        self.worker = self.root / "worker"
        for checkout in (self.candidate, self.reviewer, self.worker):
            checkout.mkdir()
            self.git(checkout, "init", "--quiet")
        self.source_path = self.candidate / "probe.splash"
        self.source_path.write_bytes(local.SOURCE)
        self.baseline = self.commit(self.candidate)
        (self.candidate / "outside.txt").write_bytes(b"a change outside the closed lane")
        self.head = self.commit(self.candidate)
        self.git(self.candidate, "update-ref", GIT_REF, self.head)
        self.objects = self.root / "candidate.git"
        self.git(self.root, "clone", "--quiet", "--bare", self.candidate, self.objects)
        (self.worker / "source.txt").write_bytes(b"approved compiler source")
        self.worker_revision = self.commit(self.worker)
        self.profile = {
            "schemaVersion": 1, "candidateRepository": CANDIDATE, "candidateRef": GIT_REF,
            "baselineCommit": self.baseline, "sourcePath": "probe.splash",
            "workerRevision": self.worker_revision, "workerDigest": local.digest(WORKER),
            "workerImage": local.IMAGE, "analysisRulesVersion": "9",
            "oracle": local.ORACLE.decode(), "limits": local.LIMITS, "mandatory": False,
        }
        self.toolchain = dict(TOOLCHAIN_PIN)
        self.output = self.root / "hosted-report"

    @staticmethod
    def git(repo, *args):
        return subprocess.check_output(
            ["git", "-C", repo, "-c", "user.name=Test", "-c", "user.email=test@example.test", *args],
            stderr=subprocess.PIPE, text=True,
        ).strip()

    def commit(self, repo):
        self.git(repo, "add", "--all")
        self.git(repo, "commit", "--quiet", "--allow-empty", "-m", "fixture")
        return self.git(repo, "rev-parse", "HEAD")

    def review_context(self):
        local.write_json(self.reviewer / "closed-vm-shadow.json", self.profile)
        local.write_json(self.reviewer / "native-build.json", self.toolchain)
        self.review_revision = self.commit(self.reviewer)
        self.api = RepositoryAPI(self.review_revision)
        return read_context(hosted_environment(self.review_revision))

    def bootstrap_worker(self, profile, toolchain, workspace, record):
        path = workspace / "worker"
        path.write_bytes(WORKER)
        record.update({
            "archiveDigest": local.digest(b"fixed Git source archive"),
            "sourceTree": self.git(self.worker, "rev-parse", self.worker_revision + "^{tree}"),
        })
        self.assertEqual(toolchain, self.toolchain)
        self.assertEqual(profile, self.profile)
        return path

    def run_local_shadow(self, *args, **kwargs):
        return run_shadow(*args, **kwargs, runner=local.simulate_worker)

    def run_local_preparation(self, *args, **kwargs):
        from test_protected_closed_vm_preparation import simulate_preparation

        return run_preparation(*args, **kwargs, runner=simulate_preparation)

    def invoke(self, *, candidate=None, bootstrap=None, build=None, mode="shadow", prepare=None, run_changes=None):
        context = self.review_context()
        if mode == "prepare_only":
            self.api.run = {
                "id": context["run"]["id"], "run_attempt": 1, "workflow_id": 950, "event": "workflow_dispatch",
                "display_title": f"Closed VM preparation · {self.head}", "path": WORKFLOW_PATH,
                "head_branch": context["branch"], "head_sha": context["revision"],
                "repository": {"id": REPOSITORY_ID}, "head_repository": {"id": REPOSITORY_ID},
                **(run_changes or {}),
            }
        with (
            patch("protected_closed_vm_hosted.provision_candidate", side_effect=candidate or (lambda *args: self.objects)),
            patch("protected_closed_vm_hosted.provision_worker", side_effect=bootstrap or self.bootstrap_worker),
            patch("protected_closed_vm_hosted.provision_image", return_value=None) as self.image_call,
            patch("protected_closed_vm_hosted.run_shadow", side_effect=build or self.run_local_shadow) as self.shadow_call,
            patch("protected_closed_vm_hosted.run_preparation", side_effect=prepare or self.run_local_preparation,
                  create=True) as self.prepare_call,
        ):
            mode_options = {} if mode == "shadow" else {"mode": mode}
            return run_hosted(self.reviewer / ".git", context, self.head, self.output, provider=self.api, **mode_options)

    def test_upload_contains_only_matched_ledgers_and_bound_provenance(self):
        preparation = self.invoke()
        self.assertEqual(preparation["status"], "ready")
        self.assertEqual(preparation["review"]["run"], {"id": 601, "attempt": 1})
        self.assertEqual(preparation["candidate"]["commit"], self.head)
        self.assertEqual(preparation["inputs"]["worker"]["actualDigest"], local.digest(WORKER))
        self.assertEqual(self.api.reads.count("repos/" + REVIEWER), 2)
        self.image_call.assert_called_once_with(local.IMAGE)
        self.assertEqual(
            {item.name for item in self.output.iterdir()},
            {"preparation.json", "shadow-receipt.json", "proposal.json", "replay.json"},
        )
        for name, value in preparation["files"].items():
            self.assertEqual(value, local.digest((self.output / name).read_bytes()))
        receipt = json.loads((self.output / "shadow-receipt.json").read_bytes())
        self.assertEqual(receipt["decision"], "unaffected")
        self.assertTrue(receipt["confirmedUnaffected"])

    def test_mismatched_worker_never_prepares_image_or_replays(self):
        self.profile["workerDigest"] = local.digest(b"some other approved worker")
        preparation = self.invoke()
        self.assertEqual((preparation["status"], preparation["reason"]), ("unavailable", "worker_digest_mismatch"))
        self.image_call.assert_not_called()
        self.assertEqual({item.name for item in self.output.iterdir()}, {"preparation.json", "shadow-receipt.json"})
        receipt = json.loads((self.output / "shadow-receipt.json").read_bytes())
        self.assertFalse(receipt["worker"]["launchAttempted"])

    def test_unavailable_required_input_leaves_only_preparation(self):
        def unavailable(*args):
            raise ReviewFailure("candidate_capture_unavailable")

        preparation = self.invoke(candidate=unavailable)
        self.assertEqual(preparation["status"], "unavailable")
        self.assertEqual(preparation["reason"], "candidate_capture_unavailable")
        self.assertNotIn("files", preparation)
        self.shadow_call.assert_not_called()
        self.image_call.assert_not_called()
        self.assertEqual({item.name for item in self.output.iterdir()}, {"preparation.json"})

    def test_changed_review_tip_prevents_publication(self):
        def advance_review(*args, **kwargs):
            receipt = self.run_local_shadow(*args, **kwargs)
            self.api.revision = "f" * 40
            return receipt

        with self.assertRaisesRegex(ReviewFailure, "review_revision_mismatch"):
            self.invoke(build=advance_review)
        self.assertFalse(self.output.exists())

    def test_extra_shadow_file_rejects_only_the_unverified_bundle(self):
        def add_extra_file(*args, **kwargs):
            receipt = self.run_local_shadow(*args, **kwargs)
            (args[-1] / "extra.txt").write_bytes(b"out of scope")
            return receipt

        preparation = self.invoke(build=add_extra_file)
        self.assertEqual(preparation["reason"], "unexpected_shadow_files")
        self.assertEqual({item.name for item in self.output.iterdir()}, {"preparation.json"})

    def test_preparation_cannot_attach_a_receipt_for_another_worker(self):
        def change_receipt(*args, **kwargs):
            receipt = self.run_local_shadow(*args, **kwargs)
            receipt["worker"]["measuredDigest"] = local.digest(b"another worker")
            local.write_json(args[-1] / "shadow-receipt.json", receipt)
            return receipt

        preparation = self.invoke(build=change_receipt)
        self.assertEqual(preparation["reason"], "shadow_preparation_mismatch")
        self.assertEqual({item.name for item in self.output.iterdir()}, {"preparation.json"})

    def test_candidate_ref_must_match_before_worker_bootstrap(self):
        def advance_candidate(*args):
            self.git(self.objects, "update-ref", GIT_REF, self.baseline)
            return self.objects

        preparation = self.invoke(candidate=advance_candidate,
                                  bootstrap=lambda *args: self.fail("wrong candidate reached worker build"))
        self.assertEqual(preparation["reason"], "candidate_commit_mismatch")
        self.assertEqual({item.name for item in self.output.iterdir()}, {"preparation.json"})

    def assert_preparation_files(self, envelope, status, expected):
        self.assertEqual(envelope["mode"], "prepare_only")
        self.assertEqual(envelope["status"], status, envelope.get("reason"))
        self.assertIs(envelope["fullReplayRequired"], True)
        self.assertEqual(set(envelope.get("files", {})), set(expected))
        self.assertEqual({item.name for item in self.output.iterdir()}, {"hosted-preparation.json", *expected})
        self.assertEqual(json.loads((self.output / "hosted-preparation.json").read_bytes()), envelope)
        for name in expected:
            self.assertEqual(envelope["files"][name], local.digest((self.output / name).read_bytes()))
        self.shadow_call.assert_not_called()

    def test_prepare_dispatch_binds_fresh_run_git_worker_and_distinct_artifact(self):
        envelope = self.invoke(mode="prepare_only")
        self.assert_preparation_files(envelope, "ready", ["preparation-receipt.json", "preparation.json"])
        self.assertEqual(envelope["dispatch"],
                         {"mode": "prepare_only", "title": f"Closed VM preparation · {self.head}", "workflowId": 950})
        self.assertEqual(self.api.reads.count(f"repos/{REVIEWER}/actions/runs/601"), 2)
        self.prepare_call.assert_called_once()
        receipt = json.loads((self.output / "preparation-receipt.json").read_bytes())
        self.assertEqual(receipt["review"]["run"], envelope["review"]["run"])
        self.assertEqual(receipt["snapshots"]["candidate"]["commit"], self.head)
        self.assertEqual(receipt["workerPreparationDigest"], envelope["files"]["preparation.json"])
        for record in (envelope, receipt):
            self.assertTrue({"decision", "confirmedUnaffected", "replayOutcomes", "ledgers"}.isdisjoint(record))

    def test_prepare_dispatch_accepts_the_exact_reviewer_branch_in_run_path(self):
        envelope = self.invoke(mode="prepare_only", run_changes={"path": f"{WORKFLOW_PATH}@main"})
        self.assert_preparation_files(envelope, "ready", ["preparation-receipt.json", "preparation.json"])

    def test_prepare_dispatch_rejects_a_different_branch_in_run_path(self):
        with self.assertRaisesRegex(ReviewFailure, "^preparation_dispatch_mismatch$"):
            self.invoke(mode="prepare_only", run_changes={"path": f"{WORKFLOW_PATH}@unprotected"})
        self.prepare_call.assert_not_called()
        self.image_call.assert_not_called()
        self.assertFalse(self.output.exists())

    def test_prepare_dispatch_rejects_a_shadow_title_before_bootstrap(self):
        with self.assertRaisesRegex(ReviewFailure, "^preparation_dispatch_mismatch$"):
            self.invoke(mode="prepare_only", run_changes={"display_title": f"Closed VM shadow · {self.head}"})
        self.prepare_call.assert_not_called()
        self.image_call.assert_not_called()
        self.assertFalse(self.output.exists())

    def test_changed_prepare_dispatch_blocks_publication(self):
        def change_run(*args, **kwargs):
            receipt = self.run_local_preparation(*args, **kwargs)
            self.api.run["workflow_id"] += 1
            return receipt

        with self.assertRaisesRegex(ReviewFailure, "^preparation_dispatch_mismatch$"):
            self.invoke(mode="prepare_only", prepare=change_run)
        self.assertFalse(self.output.exists())

    def test_prepare_preserves_explicit_fallback(self):
        self.profile["limits"] = {**local.LIMITS, "outputBytes": 1}
        envelope = self.invoke(mode="prepare_only")
        self.assert_preparation_files(envelope, "fallback", ["preparation-receipt.json", "preparation.json"])
        self.assertEqual(envelope["reasons"],
                         ["base:limits_outside_closed_profile", "candidate:limits_outside_closed_profile"])

    def test_prepare_preserves_worker_unavailable_after_launch(self):
        def worker_unavailable(*args, **kwargs):
            def fail(*unused):
                raise ReviewFailure("worker_execution_unavailable")
            return run_preparation(*args, **kwargs, runner=fail)

        envelope = self.invoke(mode="prepare_only", prepare=worker_unavailable)
        self.assert_preparation_files(envelope, "unavailable", ["preparation-receipt.json"])
        self.assertEqual(envelope["reason"], "worker_execution_unavailable")
        receipt = json.loads((self.output / "preparation-receipt.json").read_bytes())
        self.assertIs(receipt["worker"]["launchAttempted"], True)

    def test_prepare_worker_pin_mismatch_publishes_unavailable_without_image(self):
        self.profile["workerDigest"] = local.digest(b"other independently pinned worker")
        envelope = self.invoke(mode="prepare_only")
        self.assert_preparation_files(envelope, "unavailable", ["preparation-receipt.json"])
        self.assertEqual(envelope["reason"], "worker_digest_mismatch")
        self.image_call.assert_not_called()
        receipt = json.loads((self.output / "preparation-receipt.json").read_bytes())
        self.assertIs(receipt["worker"]["launchAttempted"], False)

    def test_prepare_rejects_an_attached_replay_ledger(self):
        def add_replay(*args, **kwargs):
            receipt = self.run_local_preparation(*args, **kwargs)
            (args[-1] / "replay.json").write_text("{}")
            return receipt

        envelope = self.invoke(mode="prepare_only", prepare=add_replay)
        self.assert_preparation_files(envelope, "unavailable", [])
        self.assertEqual(envelope["reason"], "unexpected_preparation_files")

    def test_prepare_rejects_receipt_tree_from_a_different_capture(self):
        def change_snapshot(*args, **kwargs):
            receipt = self.run_local_preparation(*args, **kwargs)
            receipt["snapshots"]["candidate"]["tree"] = "f" * 40
            local.write_json(args[-1] / "preparation-receipt.json", receipt)
            return receipt

        envelope = self.invoke(mode="prepare_only", prepare=change_snapshot)
        self.assert_preparation_files(envelope, "unavailable", [])
        self.assertEqual(envelope["reason"], "hosted_preparation_mismatch")

    def test_prepare_rejects_execution_fields_in_the_local_receipt(self):
        def change_worker(*args, **kwargs):
            receipt = self.run_local_preparation(*args, **kwargs)
            receipt["worker"]["replayStatus"] = "passed"
            local.write_json(args[-1] / "preparation-receipt.json", receipt)
            return receipt

        envelope = self.invoke(mode="prepare_only", prepare=change_worker)
        self.assert_preparation_files(envelope, "unavailable", [])
        self.assertEqual(envelope["reason"], "hosted_preparation_mismatch")

    def test_prepare_rechecks_the_toolchain_version_in_the_bound_report(self):
        def change_report(*args, **kwargs):
            receipt = self.run_local_preparation(*args, **kwargs)
            path = args[-1] / "preparation.json"
            report = json.loads(path.read_bytes())
            report["measurement"].update(goVersion="go1.26.4",
                                         environmentDigest=local.digest(b"closed-vm-platform-v1\ngo1.26.4\nlinux\namd64"))
            local.write_json(path, report)
            receipt["workerPreparationDigest"] = local.digest(path.read_bytes())
            local.write_json(args[-1] / "preparation-receipt.json", receipt)
            return receipt

        envelope = self.invoke(mode="prepare_only", prepare=change_report)
        self.assert_preparation_files(envelope, "unavailable", [])
        self.assertEqual(envelope["reason"], "hosted_preparation_mismatch")

    def test_prepare_uses_real_protected_worker_when_set(self):
        if not local.REAL_WORKER:
            self.skipTest("set SPLASH_TEST_CLOSED_VM_WORKER to a Linux amd64 build")
        worker = Path(local.REAL_WORKER)
        self.profile["workerDigest"] = local.digest(worker.read_bytes())
        build_info = json.loads(subprocess.check_output(["go", "version", "-m", "-json", worker]))
        self.toolchain["goVersion"] = build_info["GoVersion"]

        def bootstrap(*args):
            self.bootstrap_worker(*args)
            return worker

        envelope = self.invoke(mode="prepare_only", bootstrap=bootstrap, prepare=run_preparation)
        self.assert_preparation_files(envelope, "ready", ["preparation-receipt.json", "preparation.json"])
        report = json.loads((self.output / "preparation.json").read_bytes())
        self.assertEqual(report["candidate"]["admission"], "admitted")
        self.assertIs(report["requiresReplay"], True)

    def test_worker_stage_uses_exact_committed_archive(self):
        (self.worker / "source.txt").write_bytes(b"outside the captured revision")
        scratch = self.root / "capture"
        scratch.mkdir()
        path, manifest = stage_worker_source(self.worker / ".git", self.worker_revision, scratch)
        self.assertEqual((path / "source.txt").read_bytes(), b"approved compiler source")
        self.assertEqual(manifest["sourceTree"], self.git(self.worker, "rev-parse", self.worker_revision + "^{tree}"))
        archive = subprocess.check_output(["git", "-C", self.worker, "archive", self.worker_revision])
        self.assertEqual(manifest["archiveDigest"], local.digest(archive))
