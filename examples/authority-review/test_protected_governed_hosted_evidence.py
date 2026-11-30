import copy
from io import BytesIO
from zipfile import ZIP_DEFLATED, ZipFile

from protected_review import ReviewFailure
from test_protected_governed_build import sha256
from test_protected_governed_integration import GovernedIntegrationFixture, REVIEW_REPOSITORY, TOOL


WORKFLOW = ".github/workflows/governed-integration-build.yml"
ARTIFACT = "splash-governed-integration-build"


class FixtureProvider:
    def __init__(self, review_objects, revision, candidate, archive):
        self.review_objects = review_objects
        self.archive = archive
        self.downloads = 0
        self.run = {
            "id": 51, "status": "completed", "conclusion": "success", "run_attempt": 1,
            "event": "workflow_dispatch", "path": WORKFLOW, "workflow_id": 41,
            "head_branch": "main", "head_sha": revision, "repository": {"id": 17}, "head_repository": {"id": 17},
        }
        self.artifact = {
            "id": 61, "name": ARTIFACT, "expired": False, "size_in_bytes": len(archive),
            "digest": "sha256:" + sha256(archive),
            "workflow_run": {
                "id": 51, "repository_id": 17, "head_repository_id": 17, "head_branch": "main", "head_sha": revision,
            },
        }
        self.candidate_ref = {"name": "integration", "commit": {"sha": candidate}}
        self.responses = {
            "repos/example/reviewer": {"id": 17, "full_name": "example/reviewer", "default_branch": "main"},
            "repos/example/reviewer/branches/main": {"name": "main", "protected": True, "commit": {"sha": revision}},
            "repos/example/warehouse": {"id": 23, "full_name": "example/warehouse"},
            "repos/example/warehouse/branches/integration": self.candidate_ref,
            "repos/example/reviewer/actions/runs/51": self.run,
            "repos/example/reviewer/actions/artifacts/61": self.artifact,
        }

    def get(self, route):
        return copy.deepcopy(self.responses[route])

    def capture_review(self, policy, workspace):
        return self.review_objects

    def download(self, route, destination, *, limit):
        if route != "repos/example/reviewer/actions/artifacts/61/zip" or len(self.archive) > limit:
            raise AssertionError("unexpected governed archive request")
        self.downloads += 1
        destination.write_bytes(self.archive)


class GovernedHostedEvidenceTests(GovernedIntegrationFixture):
    def hosted_fixture(self, entry="read.splash", tool=TOOL, extra_file=False):
        self.configure(entry, tool)
        revision = self.protect()
        result = self.integrate(self.baseline, revision)
        self.assertEqual(result.returncode, 0, (result.stdout, result.stderr))
        policy = {
            "reviewRepository": REVIEW_REPOSITORY, "reviewRepositoryId": 17, "reviewBranch": "main",
            "reviewRevision": revision, "workflowId": 41,
            "candidateRepository": "https://github.com/example/warehouse",
            "candidateRepositoryId": 23, "candidateRef": "refs/heads/integration",
        }
        stream = BytesIO()
        with ZipFile(stream, "w", compression=ZIP_DEFLATED) as archive:
            for member in sorted(self.output.iterdir()):
                archive.writestr(member.name, member.read_bytes())
            if extra_file:
                archive.writestr("extra.txt", b"extra fixture member")
        provider = FixtureProvider(self.reviewer / ".git", revision, self.baseline, stream.getvalue())
        return policy, provider

    def test_verified_bytes_and_freshness_from_exact_origin(self):
        from protected_governed_hosted_evidence import collect_governed_evidence, check_governed_freshness

        policy, provider = self.hosted_fixture()
        evidence = collect_governed_evidence(policy, self.baseline, 51, 61, provider=provider)
        self.assertEqual(evidence.bundle.artifact_bytes, (self.output / "application.spb").read_bytes())
        self.assertEqual(evidence.bundle.link["artifact"]["selection"]["tool"], TOOL)
        self.assertEqual((evidence.run_id, evidence.artifact_id), (51, 61))
        self.assertEqual(evidence.archive_digest, provider.artifact["digest"])
        self.assertTrue(check_governed_freshness(policy, evidence, provider=provider))
        original = provider.artifact["digest"]
        provider.artifact["digest"] = "sha256:" + "0" * 64
        with self.assertRaisesRegex(ReviewFailure, "artifact_metadata_mismatch"):
            check_governed_freshness(policy, evidence, provider=provider)
        provider.artifact["digest"] = original
        self.git("commit", "--allow-empty", "-qm", "same content in different commit")
        provider.candidate_ref["commit"]["sha"] = self.git("rev-parse", "HEAD")
        with self.assertRaisesRegex(ReviewFailure, "candidate_advanced"):
            check_governed_freshness(policy, evidence, provider=provider)

    def test_exact_branch_qualified_workflow_is_accepted(self):
        from protected_governed_hosted_evidence import collect_governed_evidence

        policy, provider = self.hosted_fixture()
        provider.run["path"] = WORKFLOW + "@main"
        evidence = collect_governed_evidence(policy, self.baseline, 51, 61, provider=provider)
        self.assertEqual(evidence.bundle.artifact_bytes, (self.output / "application.spb").read_bytes())
        provider.run["path"] = WORKFLOW + "@another-branch"
        with self.assertRaisesRegex(ReviewFailure, "run_metadata_mismatch"):
            collect_governed_evidence(policy, self.baseline, 51, 61, provider=provider)

    def test_freshness_binds_the_original_candidate_ref(self):
        from protected_governed_hosted_evidence import collect_governed_evidence, check_governed_freshness

        policy, provider = self.hosted_fixture()
        evidence = collect_governed_evidence(policy, self.baseline, 51, 61, provider=provider)
        provider.responses["repos/example/warehouse/branches/alternate"] = {
            "name": "alternate", "commit": {"sha": self.baseline},
        }
        alternate = dict(policy, candidateRef="refs/heads/alternate")
        with self.assertRaisesRegex(ReviewFailure, "governed_origin_policy_mismatch"):
            check_governed_freshness(alternate, evidence, provider=provider)

    def test_an_unrelated_workflow_or_artifact_is_refused_before_download(self):
        from protected_governed_hosted_evidence import collect_governed_evidence

        policy, provider = self.hosted_fixture()
        provider.run["path"] = ".github/workflows/integration-build.yml"
        with self.assertRaisesRegex(ReviewFailure, "run_metadata_mismatch"):
            collect_governed_evidence(policy, self.baseline, 51, 61, provider=provider)
        provider.run["path"] = WORKFLOW
        provider.artifact["name"] = "splash-integration-build"
        with self.assertRaisesRegex(ReviewFailure, "artifact_metadata_mismatch"):
            collect_governed_evidence(policy, self.baseline, 51, 61, provider=provider)
        self.assertEqual(provider.downloads, 0)

    def test_exact_archive_and_governed_inventory_are_required(self):
        from protected_governed_hosted_evidence import collect_governed_evidence

        policy, provider = self.hosted_fixture(extra_file=True)
        with self.assertRaisesRegex(ReviewFailure, "invalid_bundle_inventory"):
            collect_governed_evidence(policy, self.baseline, 51, 61, provider=provider)
        provider.archive += b"more fixture bytes"
        provider.artifact["size_in_bytes"] = len(provider.archive)
        with self.assertRaisesRegex(ReviewFailure, "artifact_archive_mismatch"):
            collect_governed_evidence(policy, self.baseline, 51, 61, provider=provider)
