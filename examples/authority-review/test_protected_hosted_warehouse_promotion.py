import base64
from copy import deepcopy
from dataclasses import replace
from io import BytesIO
import json
import os
import subprocess
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch
from zipfile import ZIP_DEFLATED, ZipFile, ZipInfo

from protected_hosted_warehouse_promotion import create_hosted_warehouse_promotion
from protected_review import ReviewFailure, canonical_json
from protected_warehouse_staging import stage_warehouse_promotion
from test_protected_governed_build import FIXTURE, ORDER_TOOL, sha256
from test_protected_governed_hosted_evidence import ARTIFACT, WORKFLOW
from test_protected_governed_integration import TOOL
from test_protected_warehouse_staging import IMAGE, TRANSCRIPT, WarehouseStagingFixture


class LocalProvider:
    def __init__(self):
        self.responses = {}
        self.archives = {}
        self.review_objects = {}
        self.gets = []
        self.downloads = []

    def repository(self, repository, repository_id, branch, revision):
        self.responses[f"repos/{repository}"] = {
            "id": repository_id, "full_name": repository, "default_branch": branch,
        }
        self.responses[f"repos/{repository}/branches/{branch}"] = {
            "name": branch, "protected": True, "commit": {"sha": revision},
        }

    def get(self, route):
        self.gets.append(route)
        return deepcopy(self.responses[route])

    def capture_review(self, policy, workspace):
        return self.review_objects[policy["reviewRepository"], policy["reviewRevision"]]

    def download(self, route, destination, *, limit):
        data = self.archives[route]
        if len(data) != limit:
            raise AssertionError("unexpected archive bound")
        self.downloads.append(route)
        destination.write_bytes(data)


class HostedWarehousePromotionFixture(WarehouseStagingFixture):
    def hosted_fixture(self, *, authorized=False, typed_order=False):
        candidate = self.baseline
        if authorized:
            candidate = self.changed_warehouse_order()
            self.git("checkout", "-q", "--detach", self.baseline)
        provider = LocalProvider()
        policy = {
            "schemaVersion": 2 if typed_order else 1,
            "promotionRepository": "example/promotion", "promotionRepositoryId": 70,
            "promotionBranch": "main", "promotionRevision": "a" * 40,
            "candidateRepository": "https://github.com/example/warehouse", "candidateRepositoryId": 23,
            "candidateRef": "refs/heads/integration", "candidateCommit": candidate, "roles": {},
        }
        provider.repository("example/promotion", 70, "main", policy["promotionRevision"])
        provider.repository("example/warehouse", 23, "integration", candidate)
        selectors, sources = {}, {}
        roles = ("commit",) if typed_order else ("read", "commit", "shortage")
        for index, role in enumerate(roles):
            self.provision_reviewer("authority-" + role)
            if typed_order:
                self.configure("commit_order.splash", ORDER_TOOL, profile=3)
            else:
                self.configure(role + ".splash", TOOL if role == "read" else None)
            if authorized and role == "commit":
                self.sign_review(candidate)
            revision = self.protect()
            reviewer, reviewer_id = f"example/authority-{role}", 17 + index
            scope = {"reviewRepository": reviewer, "reviewRepositoryId": reviewer_id,
                     "reviewBranch": "main", "reviewRevision": revision, "workflowId": 41 + index}
            policy["roles"][role] = scope
            provider.repository(reviewer, reviewer_id, "main", revision)
            provider.review_objects[reviewer, revision] = self.reviewer / ".git"
            path = self.root / role
            result = self.integrate(candidate, revision, output=path, review_repository=reviewer)
            self.assertEqual(result.returncode, 0, (result.stdout, result.stderr))
            sources[role] = path
            stream = BytesIO()
            with ZipFile(stream, "w") as archive:
                for member in sorted(path.iterdir()):
                    archive.writestr(ZipInfo(member.name), member.read_bytes(), compress_type=ZIP_DEFLATED)
            package = stream.getvalue()
            run, artifact = 51 + index, 61 + index
            selectors[role] = {"runId": run, "artifactId": artifact}
            provider.responses[f"repos/{reviewer}/actions/runs/{run}"] = {
                "id": run, "status": "completed", "conclusion": "success", "run_attempt": 1,
                "event": "workflow_dispatch", "path": WORKFLOW, "workflow_id": scope["workflowId"],
                "head_branch": "main", "head_sha": revision, "repository": {"id": reviewer_id},
                "head_repository": {"id": reviewer_id},
            }
            artifact_route = f"repos/{reviewer}/actions/artifacts/{artifact}"
            provider.responses[artifact_route] = {
                "id": artifact, "name": ARTIFACT, "expired": False, "size_in_bytes": len(package),
                "digest": "sha256:" + sha256(package),
                "workflow_run": {"id": run, "repository_id": reviewer_id, "head_repository_id": reviewer_id,
                                 "head_branch": "main", "head_sha": revision},
            }
            provider.archives[artifact_route + "/zip"] = package
        return policy, selectors, provider, sources

    def assert_publication(self, receipt, policy, selectors, provider, sources, *, authorized=False):
        files = {f"{role}.spb" for role in sources} | {"promotion-receipt.json", "hosted-promotion-receipt.json"}
        self.assertEqual({p.name for p in self.output.iterdir()}, files)
        self.assertEqual((self.output / "hosted-promotion-receipt.json").read_bytes(), canonical_json(receipt))
        local_bytes = (self.output / "promotion-receipt.json").read_bytes()
        local = json.loads(local_bytes)
        self.assertEqual(receipt["localPromotionId"], local["promotionId"])
        self.assertEqual(receipt["localReceiptSha256"], sha256(local_bytes))
        self.assertEqual(receipt["promotionPolicySha256"], sha256(canonical_json(policy)))
        self.assertEqual(receipt["candidateRepositoryId"], 23)
        self.assertEqual(receipt["candidateCommit"], policy["candidateCommit"])
        self.assertEqual(receipt["promotionRevision"], policy["promotionRevision"])
        self.assertEqual(set(receipt["origins"]), set(sources))
        for role, source in sources.items():
            origin = receipt["origins"][role]
            scope, ids = policy["roles"][role], selectors[role]
            self.assertEqual({key: origin[key] for key in scope}, scope)
            self.assertEqual({key: origin[key] for key in ids}, ids)
            common = {key: policy[key] for key in ("candidateRepository", "candidateRepositoryId", "candidateRef")}
            self.assertEqual(origin["originPolicySha256"], sha256(canonical_json(dict(common, **scope))))
            archived = provider.archives[f"repos/{scope['reviewRepository']}/actions/artifacts/{ids['artifactId']}/zip"]
            self.assertEqual((origin["archiveDigest"], origin["archiveSize"]), ("sha256:" + sha256(archived), len(archived)))
            self.assertEqual(origin["integrationId"], local["artifacts"][role]["integrationId"])
            self.assertEqual((self.output / f"{role}.spb").read_bytes(), (source / "application.spb").read_bytes())
        self.assertEqual(local["artifacts"]["commit"]["reviewVerdict"], "authorized" if authorized else "preserved")
        unsigned = {key: value for key, value in receipt.items() if key != "hostedPromotionId"}
        namespace = (
            "splash-hosted-warehouse-typed-order-promotion-v1" if policy["schemaVersion"] == 2
            else "splash-hosted-warehouse-promotion-v1"
        )
        self.assertEqual(receipt["hostedPromotionId"], namespace + ":sha256:" + sha256(canonical_json(unsigned)))

class HostedWarehousePromotionTests(HostedWarehousePromotionFixture):
    def test_typed_order_binds_and_grades_one_authentic_origin(self):
        from protected_hosted_warehouse_promotion import create_hosted_warehouse_typed_order_promotion

        policy, selectors, provider, sources = self.hosted_fixture(typed_order=True)
        transcript = (FIXTURE / "testdata" / "typed-order-oracle.txt").read_bytes()
        oracle = replace(self.oracle, transcript=transcript)
        grade_done = []

        def grade(*args):
            self.local_grade(*args, arguments=("--typed-order-fixture",))
            self.assertFalse(self.output.exists())
            grade_done.append(len(provider.gets))

        receipt = create_hosted_warehouse_typed_order_promotion(
            policy, selectors, oracle, self.output, provider=provider, grader=grade,
        )
        self.assertEqual(receipt["schemaVersion"], 2)
        self.assert_publication(receipt, policy, selectors, provider, sources)
        self.assertEqual(len(provider.downloads), 1)
        self.assertIn("repos/example/authority-commit/actions/artifacts/61", provider.gets[grade_done[0]:])
        self.assertIn("repos/example/promotion/branches/main", provider.gets[grade_done[0]:])
        self.assertIn("repos/example/warehouse/branches/integration", provider.gets[grade_done[0]:])

    def test_typed_order_rejects_version_mixups_and_controls_that_advance(self):
        from protected_hosted_warehouse_promotion import create_hosted_warehouse_typed_order_promotion

        policy, selectors, provider, _ = self.hosted_fixture(typed_order=True)
        oracle = replace(self.oracle, transcript=(FIXTURE / "testdata" / "typed-order-oracle.txt").read_bytes())
        operations = (
            (create_hosted_warehouse_promotion, policy, selectors, "invalid_hosted_warehouse_policy"),
            (create_hosted_warehouse_typed_order_promotion, dict(policy, schemaVersion=1), selectors, "invalid_hosted_warehouse_policy"),
            (create_hosted_warehouse_typed_order_promotion, policy, dict(selectors, shortage=selectors["commit"]), "invalid_evidence_selector"),
            (create_hosted_warehouse_typed_order_promotion,
             dict(policy, roles={"commit": dict(policy["roles"]["commit"], reviewRepositoryId=policy["promotionRepositoryId"])}),
             selectors, "invalid_hosted_warehouse_policy"),
        )
        for promote, selected_policy, selected_runs, reason in operations:
            with self.subTest(reason=reason), self.assertRaisesRegex(ReviewFailure, reason):
                promote(selected_policy, selected_runs, oracle, self.output, provider=provider,
                        grader=lambda *_: self.fail("graded invalid typed inputs"))
        self.assertEqual(provider.gets, [])

        def grade(*args):
            self.local_grade(*args, arguments=("--typed-order-fixture",))
            provider.responses["repos/example/promotion/branches/main"]["commit"]["sha"] = "b" * 40

        with self.assertRaisesRegex(ReviewFailure, "promotion_revision_mismatch"):
            create_hosted_warehouse_typed_order_promotion(
                policy, selectors, oracle, self.output, provider=provider, grader=grade,
            )
        self.assertFalse(self.output.exists())

    def test_grades_preserved_warehouse_roles_and_binds_authenticated_origins(self):
        policy, selectors, provider, sources = self.hosted_fixture()
        postgrade_start = []

        def grade(*args):
            self.local_grade(*args)
            self.assertFalse(self.output.exists())
            postgrade_start.append(len(provider.gets))

        receipt = create_hosted_warehouse_promotion(policy, selectors, self.oracle, self.output, provider=provider, grader=grade)
        self.assert_publication(receipt, policy, selectors, provider, sources)
        self.assertEqual(len(provider.downloads), 3)
        for role, scope in policy["roles"].items():
            repo = scope["reviewRepository"]
            ids = selectors[role]
            for name in (f"repos/{repo}/branches/main", f"repos/{repo}/actions/runs/{ids['runId']}",
                         f"repos/{repo}/actions/artifacts/{ids['artifactId']}"):
                self.assertIn(name, provider.gets[postgrade_start[0]:])
        self.assertIn("repos/example/promotion/branches/main", provider.gets[postgrade_start[0]:])
        self.assertIn("repos/example/warehouse/branches/integration", provider.gets[postgrade_start[0]:])

    def test_authenticates_signed_warehouse_change(self):
        policy, selectors, provider, sources = self.hosted_fixture(authorized=True)
        receipt = create_hosted_warehouse_promotion(policy, selectors, self.oracle, self.output,
                                                    provider=provider, grader=self.local_grade)
        self.assert_publication(receipt, policy, selectors, provider, sources, authorized=True)
        hosted = (self.output / "hosted-promotion-receipt.json").read_bytes()
        files = {"hostedReceipt": hosted, "localReceipt": (self.output / "promotion-receipt.json").read_bytes()}
        files.update({role: (self.output / f"{role}.spb").read_bytes() for role in ("read", "commit", "shortage")})
        envelope = canonical_json({key: base64.b64encode(value).decode("ascii") for key, value in files.items()})
        with TemporaryDirectory(dir=self.root) as empty:
            result = subprocess.run([self.native_grader, "--promoted-fixture", "--receipt-sha256", sha256(hosted)],
                                    input=envelope, capture_output=True, env={"PATH": ""}, cwd=empty, check=False, timeout=10)
        self.assertEqual((result.returncode, result.stdout, result.stderr), (0, TRANSCRIPT, b""))

    def test_staged_receipt_bytes_must_match_the_grading_result(self):
        policy, selectors, provider, _ = self.hosted_fixture()

        def stage_with_noncanonical_receipt(bundles, candidate, oracle, output, **kwargs):
            receipt = stage_warehouse_promotion(bundles, candidate, oracle, output, **kwargs)
            (output / "promotion-receipt.json").write_bytes(canonical_json(receipt) + b"\n")
            return receipt

        with patch("protected_hosted_warehouse_promotion.stage_warehouse_promotion", stage_with_noncanonical_receipt):
            with self.assertRaisesRegex(ReviewFailure, "warehouse_local_receipt_mismatch"):
                create_hosted_warehouse_promotion(policy, selectors, self.oracle, self.output,
                                                  provider=provider, grader=self.local_grade)
        self.assertFalse(self.output.exists())

    @unittest.skipUnless(os.environ.get("SPLASH_TEST_ORACLE_IMAGE") == IMAGE, "requires the pinned local Docker image")
    def test_authenticated_triplet_uses_the_real_isolated_grader(self):
        policy, selectors, provider, sources = self.hosted_fixture()
        receipt = create_hosted_warehouse_promotion(policy, selectors, self.oracle, self.output, provider=provider)
        self.assert_publication(receipt, policy, selectors, provider, sources)

    def test_wrong_origin_or_active_role_fails_before_grading(self):
        policy, selectors, provider, _ = self.hosted_fixture()
        missing = {key: value for key, value in selectors.items() if key != "shortage"}
        with self.assertRaisesRegex(ReviewFailure, "invalid_evidence_selector"):
            create_hosted_warehouse_promotion(policy, missing, self.oracle, self.output, provider=provider)
        self.assertEqual(provider.gets, [])
        artifact = provider.responses["repos/example/authority-read/actions/artifacts/61"]
        association = artifact["workflow_run"]["id"]
        artifact["workflow_run"]["id"] = 999
        with self.assertRaisesRegex(ReviewFailure, "artifact_metadata_mismatch"):
            create_hosted_warehouse_promotion(policy, selectors, self.oracle, self.output, provider=provider,
                                              grader=lambda *_: self.fail("graded an unrelated origin"))
        artifact["workflow_run"]["id"] = association
        policy["roles"]["commit"] = policy["roles"]["shortage"]
        selectors["commit"] = selectors["shortage"]
        with self.assertRaisesRegex(ReviewFailure, "warehouse_artifact_role_mismatch"):
            create_hosted_warehouse_promotion(policy, selectors, self.oracle, self.output, provider=provider,
                                              grader=lambda *_: self.fail("graded an artifact in the wrong role"))
        self.assertFalse(self.output.exists())

    def test_controls_advance_after_a_passing_grade(self):
        policy, selectors, provider, _ = self.hosted_fixture()
        original = deepcopy(provider.responses)
        self.git("commit", "--allow-empty", "-qm", "later candidate with the same source bytes")
        later_candidate = self.git("rev-parse", "HEAD")
        for route, field, value, reason in (
            ("repos/example/warehouse/branches/integration", "commit", {"sha": later_candidate}, "candidate_advanced"),
            ("repos/example/authority-shortage/branches/main", "commit", {"sha": "b" * 40}, "review_revision_mismatch"),
            ("repos/example/authority-commit/actions/runs/52", "workflow_id", 99, "run_metadata_mismatch"),
            ("repos/example/authority-commit/actions/artifacts/62", "digest", "sha256:" + "c" * 64, "artifact_metadata_mismatch"),
            ("repos/example/promotion/branches/main", "commit", {"sha": "d" * 40}, "promotion_revision_mismatch"),
        ):
            provider.responses = deepcopy(original)

            def grade(*args):
                self.local_grade(*args)
                provider.responses[route][field] = value

            with self.subTest(reason=reason), self.assertRaisesRegex(ReviewFailure, reason):
                create_hosted_warehouse_promotion(policy, selectors, self.oracle, self.output, provider=provider, grader=grade)
            self.assertFalse(self.output.exists())

    def test_failed_oracle_has_no_published_output(self):
        policy, selectors, provider, _ = self.hosted_fixture()
        wrong = replace(self.oracle, transcript=TRANSCRIPT + b"another line\n")
        with self.assertRaisesRegex(ReviewFailure, "oracle_failed"):
            create_hosted_warehouse_promotion(policy, selectors, wrong, self.output, provider=provider, grader=self.local_grade)
        self.assertFalse(self.output.exists())
