"""Check protected aggregate provisioning and archive retention."""

from copy import deepcopy
import hashlib
from io import BytesIO
from pathlib import Path
import subprocess
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch
from zipfile import ZipFile

import protected_aggregate_shadow as review
from protected_review import ReviewFailure, canonical_json


class AggregateProvisioningTest(unittest.TestCase):
    def setUp(self):
        self.env = {
            "GITHUB_EVENT_NAME": "workflow_dispatch", "GITHUB_RUN_ATTEMPT": "1",
            "GITHUB_REPOSITORY": "example/reviewer", "GITHUB_REPOSITORY_ID": "101",
            "GITHUB_SHA": "1" * 40, "GITHUB_WORKFLOW_SHA": "1" * 40,
            "REVIEW_DEFAULT_BRANCH": "main", "GITHUB_REF": "refs/heads/main", "GITHUB_RUN_ID": "99",
            "GITHUB_WORKFLOW_REF": f"example/reviewer/{review.WORKFLOW}@refs/heads/main",
        }
        self.comparison = {
            "schemaVersion": 1,
            "prior": {"revision": "a" * 40, "tree": "b" * 40, "runId": 21, "attempt": 1,
                      "archiveSha256": hashlib.sha256(b"prior").hexdigest()},
            "current": {"revision": "c" * 40, "tree": "d" * 40, "runId": 22, "attempt": 2,
                        "archiveSha256": hashlib.sha256(b"current").hexdigest()},
        }
        self.job = {
            "id": 99, "run_attempt": 1, "workflow_id": 5, "event": "workflow_dispatch",
            "path": review.WORKFLOW, "head_branch": "main", "head_sha": "1" * 40,
            "repository": {"id": 101}, "head_repository": {"id": 101},
        }
        self.policy = {
            "schemaVersion": 1, "assessor": {"revision": "e" * 40, "tree": "f" * 40},
            "artifactIds": {"prior": 31, "current": 32}, "comparison": self.comparison,
        }

    def test_verify_requires_separate_current_protected_default_branch(self):
        context = review.hosted_context(self.env)
        with self.assertRaisesRegex(ReviewFailure, "independent"):
            review.hosted_context({**self.env, "GITHUB_REPOSITORY": review.PUBLISHER,
                                   "GITHUB_REPOSITORY_ID": str(review.PUBLISHER_ID),
                                   "GITHUB_WORKFLOW_REF": f"{review.PUBLISHER}/{review.WORKFLOW}@refs/heads/main"})
        with self.assertRaisesRegex(ReviewFailure, "hosted_context"):
            review.hosted_context({**self.env, "GITHUB_RUN_ATTEMPT": "2"})

        provider = FakeGitHub(context, self.job)
        self.assertEqual(review.verify_dispatch(context, provider), 5)
        for edit in ({"protected": False}, {"commit": {"sha": "f" * 40}}):
            failed = FakeGitHub(context, self.job, branch=edit)
            with self.assertRaisesRegex(ReviewFailure, "review_revision_mismatch"):
                review.verify_dispatch(context, failed)

    def test_review_policy_requires_distinct_archive_ids_and_pins(self):
        self.assertEqual(review.load_policy(canonical_json(self.policy)), self.policy)
        for policy in (
            {**self.policy, "artifactIds": {"prior": 31, "current": 31}},
            {**self.policy, "comparison": {**self.comparison, "current": self.comparison["prior"]}},
            {**self.policy, "assessor": {**self.policy["assessor"], "tree": "unpinned"}},
        ):
            with self.assertRaisesRegex(ReviewFailure, "policy"):
                review.load_policy(canonical_json(policy))

    def test_preparation_mode_requires_a_pinned_branch_and_no_current_observations(self):
        comparison = {**self.comparison, "current": {**self.comparison["current"], "sourceRef": "refs/heads/control"}}
        policy = {**self.policy, "comparison": comparison, "currentPreparation": True}
        self.assertEqual(review.load_policy(canonical_json(policy)), policy)
        with self.assertRaisesRegex(ReviewFailure, "policy"):
            review.load_policy(canonical_json({**policy, "comparison": self.comparison}))
        report = {**self.assessment(), "mode": "prospective", "current": comparison["current"]}
        report["rows"] = [{**row, "currentObservation": "not_run"} for row in report["rows"]]
        review.check_report(report, comparison, report["policySha256"], current_preparation=True)
        report["rows"][0]["currentObservation"] = "passed"
        with self.assertRaisesRegex(ReviewFailure, "assessment_mismatch"):
            review.check_report(report, comparison, report["policySha256"], current_preparation=True)

    def test_checkout_policy_is_read_from_the_pinned_git_tree(self):
        with TemporaryDirectory() as scratch:
            repository = Path(scratch)
            run = ["git", "-C", scratch]
            subprocess.run([*run, "init", "--quiet"], check=True)
            policy_file = repository / review.POLICY
            protected = canonical_json(self.policy)
            policy_file.write_bytes(protected)
            subprocess.run([*run, "add", review.POLICY], check=True)
            subprocess.run([*run, "-c", "user.name=Review fixture", "-c", "user.email=review@example.invalid",
                            "commit", "--quiet", "-m", "Pin evidence"], check=True)
            revision = subprocess.check_output([*run, "rev-parse", "HEAD"], text=True).strip()
            policy_file.write_bytes(b"changed checkout copy")
            original_execute = review.execute

            def execute_in_review(*args, **kwargs):
                return original_execute(*args, cwd=repository, **kwargs)

            with patch.object(review, "execute", side_effect=execute_in_review):
                self.assertEqual(review.policy_from_revision(revision), protected)
                with self.assertRaisesRegex(ReviewFailure, "review_checkout_mismatch"):
                    review.policy_from_revision("f" * 40)

    def test_extract_exact_inner_archive_and_reject_extra_files(self):
        pin = self.comparison["prior"]
        raw = wrapper({review.ARCHIVE: b"prior"})
        self.assertEqual(review.inner_archive(raw, pin["archiveSha256"]), b"prior")
        with self.assertRaisesRegex(ReviewFailure, "archive"):
            review.inner_archive(raw, self.comparison["current"]["archiveSha256"])
        with self.assertRaisesRegex(ReviewFailure, "archive"):
            review.inner_archive(wrapper({review.ARCHIVE: b"prior", "extra.txt": b""}), pin["archiveSha256"])

    def assessment(self):
        return {"schemaVersion": 1, "mode": "shadow", "fullReplayRequired": True,
                "ordinaryFullCIRequired": True, "policySha256": hashlib.sha256(canonical_json(self.comparison)).hexdigest(),
                "prior": self.comparison["prior"], "current": self.comparison["current"],
                "rows": [{"control": control, "lane": lane, "status": "fresh_replay_required"}
                         for control in ("outside-capture", "dormant-helper", "imported-arithmetic", "propagated-result",
                                         "removed-call", "tighter-output-budget")
                         for lane in ("vm-source", "vm-artifact", "vm-go-embedding")]}

    def test_report_requires_the_exact_control_lane_inventory(self):
        assessment = self.assessment()
        assessment["rows"][0]["control"] = "unexpected-control"
        with self.assertRaisesRegex(ReviewFailure, "assessment_mismatch"):
            review.check_report(assessment, self.comparison, assessment["policySha256"])

    def test_staged_directory_must_not_be_a_symlink(self):
        with TemporaryDirectory() as scratch:
            root = Path(scratch)
            evidence = root / "original"
            evidence.mkdir()
            (evidence / "comparison.json").write_bytes(b"same")
            redirected = root / "staged"
            redirected.symlink_to(evidence, target_is_directory=True)
            with self.assertRaisesRegex(ReviewFailure, "staged_evidence_mismatch"):
                review.verify_staged(redirected, {"comparison.json": b"same"})

    def test_publish_rejects_changed_or_added_staged_inputs(self):
        context = review.hosted_context(self.env)
        for name in ("current.zip", "extra.txt"):
            with self.subTest(name=name), TemporaryDirectory() as scratch:
                output = Path(scratch) / "evidence"

                def changed_assessment(policy, staged, workspace):
                    (staged / name).write_bytes(b"unexpected output")
                    return canonical_json(self.assessment())

                with (patch.object(review, "verify_dispatch", return_value=5),
                      patch.object(review, "policy_from_revision", return_value=canonical_json(self.policy)),
                      patch.object(review, "acquire_archive",
                                   side_effect=[(b"prior", {"id": 31}), (b"current", {"id": 32})]),
                      patch.object(review, "run_assessment", side_effect=changed_assessment)):
                    with self.assertRaisesRegex(ReviewFailure, "staged.*mismatch"):
                        review.publish(context, FakeGitHub(context, self.job), output)
                    self.assertFalse(output.exists())

    def test_publishes_exact_evidence_only_while_review_tip_is_current(self):
        context = review.hosted_context(self.env)
        policy = canonical_json(self.policy)
        result = self.assessment()
        for valid in (True, False):
            with self.subTest(valid=valid), TemporaryDirectory() as scratch:
                output = Path(scratch) / "evidence"
                with (patch.object(review, "verify_dispatch", side_effect=[5, 5 if valid else
                      ReviewFailure("review_revision_mismatch")]),
                      patch.object(review, "policy_from_revision", return_value=policy),
                      patch.object(review, "acquire_archive",
                                   side_effect=[(b"prior", {"id": 31}), (b"current", {"id": 32})]),
                      patch.object(review, "run_assessment", return_value=canonical_json(result))):
                    if not valid:
                        with self.assertRaisesRegex(ReviewFailure, "review_revision_mismatch"):
                            review.publish(context, FakeGitHub(context, self.job), output)
                        self.assertFalse(output.exists())
                        continue
                    receipt = review.publish(context, FakeGitHub(context, self.job), output)
                self.assertEqual((output / "prior.zip").read_bytes(), b"prior")
                self.assertEqual((output / "current.zip").read_bytes(), b"current")
                self.assertEqual((output / review.POLICY).read_bytes(), policy)
                self.assertEqual(receipt["review"]["run"], {"id": 99, "attempt": 1})
                self.assertTrue(receipt["fullReplayRequired"])
                self.assertIn("assessment.json", receipt["filesSha256"])


def wrapper(files):
    raw = BytesIO()
    with ZipFile(raw, "w") as output:
        for name, data in files.items():
            output.writestr(name, data)
    return raw.getvalue()


class FakeGitHub:
    def __init__(self, context, job, branch=None):
        self.repo = {"id": context["repositoryId"], "full_name": context["repository"],
                     "default_branch": context["branch"]}
        self.branch = {"name": context["branch"], "protected": True, "commit": {"sha": context["revision"]},
                       **(branch or {})}
        self.job = deepcopy(job)

    def get(self, route):
        if "/branches/" in route:
            return self.branch
        return self.job if "/actions/runs/" in route else self.repo


if __name__ == "__main__":
    unittest.main()
