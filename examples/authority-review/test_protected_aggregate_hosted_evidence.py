"""Check readback from an exact protected reviewer origin."""

from copy import deepcopy
from io import BytesIO
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch
from zipfile import ZipFile

import protected_aggregate_hosted_evidence as hosted
import protected_aggregate_shadow as review
from protected_build import sha256
from protected_review import ReviewFailure, canonical_json


class ProtectedAggregateReadbackTest(unittest.TestCase):
    def setUp(self):
        self.ro = {
            "schemaVersion": 1, "reviewRepository": "example/reviewer", "reviewRepositoryId": 23,
            "reviewBranch": "main", "reviewRevision": "a" * 40, "workflowId": 9, "runId": 11, "artifactId": 12,
        }
        self.current = "b" * 40
        self.ref = "refs/heads/validation/candidate"
        self.before_bytes, self.after_bytes = b"retained replay", b"retained preparation"
        self.policy = canonical_json({
            "schemaVersion": 1, "currentPreparation": True,
            "assessor": {"revision": "e" * 40, "tree": "f" * 40},
            "artifactIds": {"prior": 121, "current": 122},
            "comparison": {
                "schemaVersion": 1,
                "prior": {"revision": "c" * 40, "tree": "d" * 40, "runId": 71, "attempt": 1,
                          "archiveSha256": sha256(self.before_bytes)},
                "current": {"revision": self.current, "tree": "d" * 40, "runId": 72, "attempt": 1,
                            "sourceRef": self.ref, "archiveSha256": sha256(self.after_bytes)},
            },
        })

    def make_files(self, *, substituted=False):
        policy = review.load_policy(self.policy)
        comparison = policy["comparison"]
        report = {"schemaVersion": 1, "mode": "prospective", "fullReplayRequired": True,
                  "ordinaryFullCIRequired": True, "policySha256": sha256(canonical_json(comparison)),
                  "prior": comparison["prior"], "current": comparison["current"],
                  "rows": [{"control": control, "lane": lane, "status": "fresh_replay_required",
                            "currentObservation": "not_run"} for control, lane in sorted(review.PAIRS)]}
        files = {review.POLICY: self.policy, "comparison.json": canonical_json(comparison),
                 "prior.zip": self.before_bytes, "current.zip": b"substituted" if substituted else self.after_bytes,
                 "assessment.json": canonical_json(report)}
        context = {"repository": self.ro["reviewRepository"], "repositoryId": self.ro["reviewRepositoryId"],
                   "branch": "main", "revision": self.ro["reviewRevision"], "workflow": review.WORKFLOW,
                   "workflowId": 9, "run": {"id": 11, "attempt": 1}}
        files["review-receipt.json"] = canonical_json(
            {"schemaVersion": 1, "mode": "prospective", "review": context, "assessor": policy["assessor"],
             "producerArtifacts": {side: {"id": policy["artifactIds"][side], "wrapperSha256": "sha256:" + "1" * 64}
                                   for side in review.SIDES},
             "filesSha256": {key: sha256(value) for key, value in files.items()},
             "fullReplayRequired": True, "ordinaryFullCIRequired": True})
        return files

    def test_authenticates_exact_retained_evidence_without_requiring_upstream_downloads(self):
        output, provider = self.collect(self.make_files())
        self.assertEqual(output["assessment"]["mode"], "prospective")
        self.assertTrue(output["fullReplayRequired"])
        self.assertEqual(output["archiveSha256"], provider.origin["archiveSha256"])
        self.assertEqual(provider.downloaded, 1)
        self.assertTrue(all(route.endswith("/attempts/1") for route in provider.requested if "/actions/runs/" in route))

    def test_changed_inner_archive_fails_even_with_self_consistent_retained_hashes(self):
        with self.assertRaisesRegex(ReviewFailure, "producer_archive"):
            self.collect(self.make_files(substituted=True))

    def test_returns_no_assessment_if_candidate_moves_during_read(self):
        with self.assertRaisesRegex(ReviewFailure, "candidate_advanced"):
            self.collect(self.make_files(), advance=True)

    def test_returns_no_assessment_if_review_policy_is_superseded_or_archive_origin_changes(self):
        for route, fields, reason in (
            ("repos/example/reviewer/branches/main", {"commit": {"sha": "f" * 40}}, "review_revision"),
            ("repos/example/reviewer/branches/main", {"protected": False}, "review_revision"),
            ("repos/example/reviewer/actions/artifacts/12", {"digest": "sha256:" + "0" * 64}, "archive_digest"),
            ("repos/example/reviewer/actions/runs/11/attempts/1", {"run_attempt": 2}, "run_metadata"),
        ):
            with self.subTest(route=route, fields=fields), self.assertRaisesRegex(ReviewFailure, reason):
                self.collect(self.make_files(), change=(route, fields))

    def collect(self, files, *, advance=False, change=None):
        content = BytesIO()
        with ZipFile(content, "w") as archive:
            for name, data in files.items():
                archive.writestr(name, data)
        data = content.getvalue()
        origin = {**self.ro, "archiveSha256": sha256(data)}
        provider = Provider(origin, data, self.current, advance)
        if change is not None:
            route, fields = change
            provider.responses[route].update(fields)
        with TemporaryDirectory() as scratch:
            pin = Path(scratch) / "origin.json"
            pin.write_bytes(canonical_json(origin))
            with patch.object(hosted, "capture_policy", return_value=self.policy):
                return hosted.collect(pin, self.current, provider=provider), provider


class Provider:
    def __init__(self, origin, data, candidate, advance):
        self.origin = origin
        self.data = data
        self.downloaded = 0
        self.requested = []
        self.candidate = candidate
        self.advance = advance
        revision = origin["reviewRevision"]
        identity = {"id": origin["reviewRepositoryId"]}
        self.responses = {
            "repos/example/reviewer": {**identity, "full_name": "example/reviewer", "default_branch": "main"},
            "repos/example/reviewer/branches/main": {"name": "main", "protected": True, "commit": {"sha": revision}},
            "repos/example/reviewer/actions/runs/11/attempts/1": {
                "id": 11, "head_sha": revision, "head_branch": "main", "run_attempt": 1,
                "status": "completed", "conclusion": "success", "workflow_id": 9, "event": "workflow_dispatch",
                "path": review.WORKFLOW, "repository": identity, "head_repository": identity,
            },
            "repos/example/reviewer/actions/artifacts/12": {
                "id": 12, "name": "splash-protected-aggregate-shadow", "expired": False, "size_in_bytes": len(data),
                "digest": "sha256:" + origin["archiveSha256"], "workflow_run": {
                    "id": 11, "repository_id": 23, "head_repository_id": 23, "head_branch": "main", "head_sha": revision}},
            "repos/gosplash/splash": {"id": review.PUBLISHER_ID, "full_name": review.PUBLISHER},
        }

    def get(self, route):
        self.requested.append(route)
        if route == "repos/gosplash/splash/branches/validation%2Fcandidate":
            commit = "f" * 40 if self.advance and self.downloaded else self.candidate
            return {"name": "validation/candidate", "commit": {"sha": commit}}
        return deepcopy(self.responses[route])

    def download(self, route, destination, *, limit):
        if route != "repos/example/reviewer/actions/artifacts/12/zip" or limit != len(self.data):
            raise AssertionError(f"unexpected archive request {route}")
        self.downloaded += 1
        destination.write_bytes(self.data)


if __name__ == "__main__":
    unittest.main()
