import json
import os
import shutil
import struct
import subprocess
import unittest
from unittest.mock import patch
import zipfile
import zlib

from protected_build import GO_BUILD_FLAGS, GO_ENV, GO_MODULE, load_profile
from protected_integration import link_build
from protected_review import ReviewFailure, canonical_json, evaluate, load_policy
from test_protected_build import NativeBuildFixture, sha256


ORACLE_IMAGE = "python@sha256:f0fa218d5b06f9b9235024fa061cde2cb141f726de52134471053d2d9b5324a3"
ORACLE_CASE = {"args": [], "stdin": "", "stdout": "17\n"}


def elf_fixture(machine=62):
    identification = b"\x7fELF\x02\x01\x01" + bytes(9)
    return identification + struct.pack("<HHI", 2, machine, 1) + bytes(40)


class FixtureProvider:
    def __init__(self, fixture, revision):
        self.fixture = fixture
        self.responses = {
            "repos/example/reviewer": {"id": 17, "full_name": "example/reviewer", "default_branch": "main"},
            "repos/example/warehouse": {"id": 23, "full_name": "example/warehouse"},
            "repos/example/reviewer/branches/main": {
                "name": "main", "protected": True, "commit": {"sha": revision},
            },
            "repos/example/warehouse/branches/main": {
                "name": "main", "commit": {"sha": fixture.baseline},
            },
            "repos/example/reviewer/actions/runs/51": {
                "id": 51, "status": "completed", "conclusion": "success", "run_attempt": 1,
                "event": "workflow_dispatch", "path": ".github/workflows/integration-build.yml",
                "workflow_id": 41, "head_branch": "main", "head_sha": revision,
                "repository": {"id": 17}, "head_repository": {"id": 17},
            },
            "repos/example/reviewer/actions/artifacts/61": {
                "id": 61, "name": "splash-integration-build", "expired": False,
                "size_in_bytes": fixture.archive.stat().st_size,
                "digest": "sha256:" + sha256(fixture.archive.read_bytes()),
                "workflow_run": {
                    "id": 51, "repository_id": 17, "head_repository_id": 17,
                    "head_branch": "main", "head_sha": revision,
                },
            },
        }
        self.artifact = self.responses["repos/example/reviewer/actions/artifacts/61"]
        self.run = self.responses["repos/example/reviewer/actions/runs/51"]

    def get(self, route):
        return self.responses[route]

    def capture_review(self, policy, workspace):
        return self.fixture.review_repo / ".git"

    def download(self, route, destination):
        assert route == "repos/example/reviewer/actions/artifacts/61/zip"
        shutil.copyfile(self.fixture.archive, destination)


class ProtectedPromotionTests(NativeBuildFixture):
    def setUp(self):
        super().setUp()
        self.review_repo = self.root / "reviewer"
        self.review_repo.mkdir()
        self.review_git("init", "-q")
        shutil.copyfile(self.policy_path, self.review_repo / "policy.json")
        shutil.copyfile(self.profile_path, self.review_repo / "native-build.json")
        (self.review_repo / "integration.json").write_text('{"schemaVersion":1,"candidateRef":"refs/heads/main"}')
        self.signers = self.review_repo / "allowed_signers"
        self.signers.write_bytes(b"")
        self.decision_dir = self.review_repo / "decisions"
        self.decision_dir.mkdir()
        self.oracle = self.root / "oracle.json"
        self.oracle.write_bytes(canonical_json({"schemaVersion": 1, "cases": [ORACLE_CASE]}))
        self.promotion_path = self.root / "promotion.json"
        self.archive = self.root / "integration.zip"
        self.bundle = self.root / "integration"
        self.bundle.mkdir()
        self.gradings = 0

    def review_git(self, *args):
        return subprocess.check_output(
            ["git", "-C", self.review_repo, "-c", "user.name=Reviewer", "-c",
             "user.email=reviewer@example.test", *args], stderr=subprocess.PIPE, text=True,
        ).strip()

    def record_bundle(self, authorized=False, *, executable=None, artifact_kind="go-native-executable"):
        if authorized:
            self.entry.write_text(self.entry.read_text() + "fn receiving() needs DB.write {}\n")
            self.candidate = self.commit()
        else:
            self.candidate = self.baseline
        args = (self.policy_path, self.repository / ".git", self.candidate, self.verifier)
        request = self.bundle / "review-request.json"
        if authorized:
            report = evaluate(*args, request_path=request)
            self.assertEqual(report["verdict"], "review_required")
            key = self.root / "test-reviewer"
            subprocess.run(["ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", key], check=True)
            subprocess.run(
                ["ssh-keygen", "-Y", "sign", "-f", key, "-n", "authority-review@gosplash.dev", request],
                capture_output=True, check=True,
            )
            signature = self.bundle / "decision.sig"
            request.with_suffix(".json.sig").rename(signature)
            shutil.copyfile(signature, self.decision_dir / f"{self.candidate}.sig")
            self.signers.write_text(
                'splash-authority-review namespaces="authority-review@gosplash.dev" ' + key.with_suffix(".pub").read_text()
            )
            report = evaluate(*args, signature=signature, signers=self.signers)
            self.assertEqual(report["verdict"], "authorized", report)
        else:
            report = evaluate(*args)
            self.assertEqual(report["verdict"], "preserved", report)
        self.review_git("add", "--all")
        self.review_git("commit", "-qm", "protected controls")
        self.revision = self.review_git("rev-parse", "HEAD")
        self.promotion_path.write_bytes(canonical_json({
            "schemaVersion": 1, "reviewRepository": "example/reviewer", "reviewRepositoryId": 17,
            "reviewBranch": "main", "reviewRevision": self.revision, "workflowId": 41,
            "candidateRepository": "https://github.com/example/warehouse", "candidateRepositoryId": 23,
            "candidateRef": "refs/heads/main", "oracleImage": ORACLE_IMAGE,
            "oracleSha256": sha256(self.oracle.read_bytes()),
        }))

        emission = json.loads(subprocess.check_output(
            [self.verifier, "emit", self.entry, "--json", "--executable"],
        ))
        source_artifact = emission["artifact"]
        (self.bundle / "main.go").write_bytes(source_artifact.pop("source").encode())
        (self.bundle / "go.mod").write_bytes(GO_MODULE)
        self.executable = elf_fixture() if executable is None else executable
        (self.bundle / "splash-app").write_bytes(self.executable)
        policy, policy_digest = load_policy(self.policy_path)
        profile, profile_digest = load_profile(self.profile_path)
        receipt = {
            "schemaVersion": 1, "candidateRepository": policy["candidateRepository"],
            "candidateCommit": self.candidate, "baselineCommit": self.baseline, "entry": policy["entry"],
            "sourcePolicySha256": policy_digest, "buildProfileSha256": profile_digest,
            "verification": emission["verification"], "goSource": source_artifact,
            "build": {
                "goArchiveSha256": profile["goArchiveSha256"], "goVersion": profile["goVersion"],
                "moduleFileDigest": "sha256:" + sha256(GO_MODULE), "telemetryMode": "off",
                "flags": list(GO_BUILD_FLAGS), "environment": GO_ENV,
            },
            "artifact": {
                "name": "splash-app", "kind": artifact_kind, "size": len(self.executable),
                "digest": "sha256:" + sha256(self.executable),
            },
        }
        receipt["receiptId"] = "splash-native-build-v1:sha256:" + sha256(canonical_json(receipt))
        (self.bundle / "build-receipt.json").write_bytes(canonical_json(receipt))
        (self.bundle / "authority-review.json").write_bytes(canonical_json(report))
        link = link_build(self.bundle, report, policy, profile_digest, "example/reviewer", self.revision,
                          "refs/heads/main", sha256(self.signers.read_bytes()))
        (self.bundle / "integration-receipt.json").write_bytes(canonical_json(link))
        self.package()
        self.provider = FixtureProvider(self, self.revision)
        self.provider.responses["repos/example/warehouse/branches/main"]["commit"]["sha"] = self.candidate

    def package(self):
        with zipfile.ZipFile(self.archive, "w", compression=zipfile.ZIP_DEFLATED) as archive:
            for path in sorted(self.bundle.iterdir()):
                archive.write(path, path.name)
        if hasattr(self, "provider"):
            self.provider.artifact.update(
                digest="sha256:" + sha256(self.archive.read_bytes()), size_in_bytes=self.archive.stat().st_size,
            )

    def grade(self, executable, image, cases):
        self.assertEqual(image, ORACLE_IMAGE)
        self.assertEqual(cases, [ORACLE_CASE])
        self.assertEqual(executable.read_bytes(), self.executable)
        self.gradings += 1

    def promote(self, grader=None):
        from protected_promotion import create_promotion

        return create_promotion(self.promotion_path, self.oracle, 51, 61, self.output,
                                provider=self.provider, grader=grader or self.grade)

    def assert_rejected(self, reason, grader=None, grading_calls=0):
        with self.assertRaisesRegex(ReviewFailure, "^" + reason + "$"):
            self.promote(grader)
        self.assertFalse(self.output.exists())
        self.assertEqual(self.gradings, grading_calls)

    def test_promotes_exact_preserving_bytes_only_after_grading(self):
        self.record_bundle()
        self.promote()
        self.assertEqual(self.gradings, 1)
        self.assertEqual((self.output / "splash-app").read_bytes(), self.executable)
        receipt = json.loads((self.output / "promotion-receipt.json").read_bytes())
        self.assertEqual(receipt["candidateCommit"], self.candidate)
        self.assertEqual(receipt["artifact"]["kind"], "go-native-executable")
        self.assertEqual(receipt["artifact"]["digest"], "sha256:" + sha256(self.executable))
        self.assertEqual(receipt["oracleSha256"], sha256(self.oracle.read_bytes()))
        self.assertEqual(receipt["reviewVerdict"], "preserved")

    def test_promotes_fresh_signed_authority_decision(self):
        self.record_bundle(authorized=True)
        self.promote()
        self.assertEqual(self.gradings, 1)
        receipt = json.loads((self.output / "promotion-receipt.json").read_bytes())
        self.assertEqual(receipt["reviewVerdict"], "authorized")

    def test_unassociated_artifact_is_rejected_before_grading(self):
        self.record_bundle()
        self.provider.artifact["workflow_run"]["id"] = 99
        self.assert_rejected("artifact_metadata_mismatch")

    def test_run_must_identify_the_first_attempt_of_the_approved_workflow(self):
        self.record_bundle()
        original = self.provider.run.copy()
        for label, changes in (("different workflow", {"workflow_id": 42}), ("rerun", {"run_attempt": 2})):
            with self.subTest(label=label):
                self.provider.run.update(original)
                self.provider.run.update(changes)
                self.assert_rejected("run_metadata_mismatch")

    def test_stale_protected_revision_is_rejected_before_grading(self):
        self.record_bundle(authorized=True)
        self.provider.responses["repos/example/reviewer/branches/main"]["commit"]["sha"] = "a" * 40
        self.assert_rejected("review_revision_mismatch")

    def test_current_candidate_a_different_commit_is_rejected(self):
        self.record_bundle()
        self.provider.responses["repos/example/warehouse/branches/main"]["commit"]["sha"] = "a" * 40
        self.assert_rejected("review_build_mismatch|integration_receipt_mismatch")

    def test_transport_digest_precedes_bundle_processing(self):
        self.record_bundle()
        self.archive.write_bytes(self.archive.read_bytes() + b"\n")
        self.assert_rejected("artifact_archive_mismatch")

    def test_executable_substitution_is_rejected_even_with_matching_archive_digest(self):
        self.record_bundle()
        (self.bundle / "splash-app").write_bytes(b"unexpected executable")
        self.package()
        self.assert_rejected("native_bundle_mismatch|integration_receipt_mismatch")

    def test_modified_verified_go_is_rejected_before_grading(self):
        self.record_bundle()
        path = self.bundle / "main.go"
        path.write_bytes(path.read_bytes() + b"\n")
        self.package()
        self.assert_rejected("invalid_emission")

    def test_bundle_requires_closed_inventory(self):
        self.record_bundle()
        (self.bundle / "extra.json").write_text("{}")
        self.package()
        self.assert_rejected("invalid_bundle_inventory")

    def test_corrupt_member_reports_an_archive_error(self):
        self.record_bundle()
        with patch.object(zipfile.ZipExtFile, "read", side_effect=zlib.error("corrupt fixture")):
            self.assert_rejected("invalid_bundle_archive")

    def test_selected_incomplete_effect_evidence_is_rejected(self):
        self.record_bundle()
        report = self.bundle / "authority-review.json"
        body = json.loads(report.read_bytes())
        body["preservation"]["properties"][0]["complete"] = False
        report.write_bytes(canonical_json(body))
        self.package()
        self.assert_rejected("invalid_verifier_result")

    def rewrite_native_receipt(self, edit):
        path = self.bundle / "build-receipt.json"
        receipt = json.loads(path.read_bytes())
        del receipt["receiptId"]
        edit(receipt)
        receipt["receiptId"] = "splash-native-build-v1:sha256:" + sha256(canonical_json(receipt))
        path.write_bytes(canonical_json(receipt))
        self.package()

    def test_different_analysis_or_verifier_is_rejected(self):
        self.record_bundle()
        original = (self.bundle / "build-receipt.json").read_bytes()
        for key, prefix in (("analysisId", "splash-analysis-v1:sha256:"), ("compilerDigest", "sha256:")):
            with self.subTest(key=key):
                (self.bundle / "build-receipt.json").write_bytes(original)
                self.rewrite_native_receipt(lambda receipt: receipt["verification"].update({key: prefix + "0" * 64}))
                self.assert_rejected("invalid_emission")

    def test_missing_native_receipt_is_rejected(self):
        self.record_bundle()
        (self.bundle / "build-receipt.json").unlink()
        self.package()
        self.assert_rejected("invalid_bundle_inventory")

    def test_changed_build_recipe_is_rejected(self):
        self.record_bundle()
        self.rewrite_native_receipt(lambda receipt: receipt["build"].update(goArchiveSha256="0" * 64))
        self.assert_rejected("native_bundle_mismatch")

    def test_authenticated_bundle_with_incorrect_native_target_is_rejected(self):
        self.record_bundle(executable=elf_fixture(machine=183))
        self.assert_rejected("native_target_mismatch")

    def test_authenticated_bundle_with_incorrect_artifact_kind_is_rejected(self):
        self.record_bundle(artifact_kind="splash-bytecode")
        self.assert_rejected("native_bundle_mismatch")

    def test_executable_replaced_during_grading_is_not_staged(self):
        self.record_bundle()

        def grade_and_replace(executable, image, cases):
            self.grade(executable, image, cases)
            executable.chmod(0o755)
            executable.write_bytes(elf_fixture() + b"replacement")

        self.assert_rejected("graded_binary_mismatch", grade_and_replace, grading_calls=1)

    def test_failed_grade_and_advanced_candidate_leave_no_output(self):
        self.record_bundle()

        def fail(*args):
            self.grade(*args)
            raise ReviewFailure("oracle_failed")

        self.assert_rejected("oracle_failed", fail, grading_calls=1)

        def advance(*args):
            self.grade(*args)
            self.provider.responses["repos/example/warehouse/branches/main"]["commit"]["sha"] = "a" * 40

        self.assert_rejected("candidate_advanced", advance, grading_calls=2)

    def test_oracle_cleanup_failure_prevents_publication_without_masking_grade_failure(self):
        from protected_promotion import grade_program

        for grade_error, reason in ((None, "oracle_cleanup_failed"), (ReviewFailure("oracle_failed"), "oracle_failed")):
            with self.subTest(reason=reason), patch("protected_promotion.subprocess.run") as docker:
                docker.side_effect = [subprocess.CompletedProcess([], 0), subprocess.CompletedProcess([], 1)]
                with patch("protected_promotion.check_case", side_effect=grade_error):
                    with self.assertRaisesRegex(ReviewFailure, "^" + reason + "$"):
                        grade_program(self.root / "fixture", ORACLE_IMAGE, [ORACLE_CASE])

    @unittest.skipUnless(os.environ.get("SPLASH_TEST_ORACLE_IMAGE"), "needs the already pulled oracle image")
    def test_real_offline_docker_oracle_grades_linux_executable(self):
        from protected_promotion import grade_program

        source = self.root / "main.go"
        source.write_text('package main\nimport "fmt"\nfunc main() { fmt.Println(17) }\n')
        binary = self.root / "oracle-fixture"
        subprocess.run(["go", "build", "-o", binary, source], check=True,
                       env=dict(os.environ, GOOS="linux", GOARCH="amd64", CGO_ENABLED="0"))
        image = os.environ["SPLASH_TEST_ORACLE_IMAGE"]
        grade_program(binary, image, [ORACLE_CASE])
        with self.assertRaisesRegex(ReviewFailure, "^oracle_failed$"):
            grade_program(binary, image, [dict(ORACLE_CASE, stdout="18\n")])


if __name__ == "__main__":
    unittest.main()
