import base64
from dataclasses import replace
import json
import os
import unittest

import protected_warehouse_staging as staging
from governed_promotion_evidence import verify_governed_bundle
from protected_review import ReviewFailure, canonical_json
from test_protected_governed_build import FIXTURE, ORDER_TOOL, sha256
from test_protected_governed_integration import REVIEW_REPOSITORY
from test_protected_warehouse_staging import IMAGE, WarehouseStagingFixture


TRANSCRIPT = b"typed Warehouse staging fixture\n"


class WarehouseTypedOrderStagingTests(WarehouseStagingFixture):
    def verified_order(self, tool=ORDER_TOOL, profile=3):
        self.configure("commit_order.splash", tool, profile=profile)
        revision = self.protect()
        path = self.root / "order-bundle"
        result = self.integrate(self.baseline, revision, output=path)
        self.assertEqual(result.returncode, 0, (result.stdout, result.stderr))
        config = {
            "reviewRepository": REVIEW_REPOSITORY, "reviewRevision": revision,
            "candidateRepository": "https://github.com/example/warehouse", "candidateRef": "refs/heads/integration",
        }
        bundle = verify_governed_bundle(path, config, self.baseline, self.reviewer / ".git")
        return bundle, staging.CandidatePin(config["candidateRepository"], config["candidateRef"], self.baseline)

    def test_stages_exact_typed_bytes_after_grade_and_freshness(self):
        bundle, candidate = self.verified_order()
        pinned = json.loads(canonical_json(bundle.link))
        oracle = replace(self.oracle, transcript=TRANSCRIPT)
        bundles = {"commit": bundle}
        evidence = []

        def grade(executable, image, cases):
            self.assertEqual(executable.read_bytes(), self.linux_grader.read_bytes())
            self.assertEqual(image, IMAGE)
            self.assertEqual(cases, [{
                "args": ["--typed-order-fixture"],
                "stdin": canonical_json({"commit": base64.b64encode(bundle.artifact_bytes).decode("ascii")}).decode("ascii"),
                "stdout": TRANSCRIPT.decode("ascii"),
            }])
            self.assertFalse(self.output.exists())
            evidence.append("graded")

        def fresh():
            self.assertEqual(evidence, ["graded"])
            self.assertFalse(self.output.exists())
            bundle.link["artifact"]["selection"]["tool"]["name"] = "changed"
            bundles.clear()
            evidence.append("fresh")
            return True

        receipt = staging.stage_warehouse_typed_order_promotion(bundles, candidate, oracle, self.output, grader=grade, check_freshness=fresh)
        self.assertEqual(evidence, ["graded", "fresh"])
        self.assertEqual({path.name for path in self.output.iterdir()}, {"commit.spb", "promotion-receipt.json"})
        self.assertEqual((self.output / "commit.spb").read_bytes(), bundle.artifact_bytes)
        self.assertEqual((self.output / "promotion-receipt.json").read_bytes(), canonical_json(receipt))
        expected = {
            "schemaVersion": 1, "candidateRepository": candidate.repository, "candidateRef": candidate.ref,
            "candidateCommit": candidate.commit,
            "oracle": {
                "kind": "warehouse-governed-typed-order-fixture", "graderDigest": oracle.grader_digest,
                "image": IMAGE, "transcriptDigest": "sha256:" + sha256(TRANSCRIPT),
            },
            "artifacts": {"commit": {
                **{key: pinned[key] for key in (
                    "integrationId", "buildReceiptId", "verificationId", "contractId", "candidateAnalysisId",
                    "candidateSourceId", "entry", "baselineCommit", "reviewRepository", "reviewRevision",
                    "sourcePolicySha256", "signerPolicySha256", "verifierSha256", "buildProfileSha256",
                )},
                "reviewVerdict": pinned["verdict"], "artifact": dict(pinned["artifact"], name="commit.spb"),
            }},
        }
        expected["promotionId"] = "splash-governed-warehouse-typed-order-promotion-v1:sha256:" + sha256(canonical_json(expected))
        self.assertEqual(receipt, expected)

    @unittest.skipUnless(os.environ.get("SPLASH_TEST_ORACLE_IMAGE") == IMAGE, "requires the pinned local Docker image")
    def test_pinned_linux_grader_stages_the_checked_order_artifact(self):
        bundle, candidate = self.verified_order()
        transcript = (FIXTURE / "testdata" / "typed-order-oracle.txt").read_bytes()
        oracle = replace(self.oracle, transcript=transcript)
        receipt = staging.stage_warehouse_typed_order_promotion(
            {"commit": bundle}, candidate, oracle, self.output, check_freshness=lambda: True,
        )
        self.assertEqual((self.output / "commit.spb").read_bytes(), bundle.artifact_bytes)
        self.assertEqual((self.output / "promotion-receipt.json").read_bytes(), canonical_json(receipt))
        self.assertEqual(receipt["oracle"]["transcriptDigest"], "sha256:" + sha256(transcript))

    def test_profile_2_with_matching_checked_selector_is_refused_before_grading(self):
        app = self.repository / "app"
        read_source = (app / "read.splash").read_text()
        (app / "commit_order.splash").write_text(
            read_source.replace("module governed_read", "module governed_order").replace("tool fn stock(", "tool fn commit_order(")
        )
        self.baseline = self.commit()
        bundle, candidate = self.verified_order(profile=2)
        self.assertEqual(bundle.link["artifact"]["selection"]["tool"], ORDER_TOOL)
        with self.assertRaisesRegex(ReviewFailure, "warehouse_artifact_mismatch"):
            staging.stage_warehouse_typed_order_promotion({"commit": bundle}, candidate, self.oracle, self.output,
                             grader=lambda *_: self.fail("graded the legacy profile"), check_freshness=lambda: True)
        self.assertFalse(self.output.exists())

    def test_profile_3_with_different_checked_selector_is_refused_before_grading(self):
        entry = self.repository / "app/commit_order.splash"
        entry.write_text(entry.read_text().replace("tool fn commit_order(", "tool fn other_order("))
        self.baseline = self.commit()
        bundle, candidate = self.verified_order(tool=dict(ORDER_TOOL, name="other_order"))
        with self.assertRaisesRegex(ReviewFailure, "warehouse_artifact_role_mismatch"):
            staging.stage_warehouse_typed_order_promotion({"commit": bundle}, candidate, self.oracle, self.output,
                             grader=lambda *_: self.fail("graded an unexpected selector"), check_freshness=lambda: True)
        self.assertFalse(self.output.exists())

    def test_existing_three_role_staging_refuses_the_typed_order(self):
        regular, candidate = self.verified_snapshots()
        bundle, _ = self.verified_order()
        with self.assertRaisesRegex(ReviewFailure, "warehouse_artifact_role_mismatch"):
            staging.stage_warehouse_promotion({**regular, "commit": bundle}, candidate, self.oracle, self.output,
                                              grader=lambda *_: self.fail("graded a typed artifact in the legacy lane"))
        self.assertFalse(self.output.exists())

    def test_failed_grade_stale_inputs_and_wrong_pins_leave_no_output(self):
        bundle, candidate = self.verified_order()
        bundles = {"commit": bundle}
        for snapshots, pin, reason in (
            ({**bundles, "shortage": bundle}, candidate, "warehouse_artifact_inventory_mismatch"),
            (bundles, replace(candidate, ref="refs/heads/other"), "warehouse_candidate_mismatch"),
            ({"commit": replace(bundle, artifact_bytes=bundle.artifact_bytes[:-1])}, candidate, "warehouse_artifact_mismatch"),
        ):
            with self.subTest(reason=reason), self.assertRaisesRegex(ReviewFailure, reason):
                staging.stage_warehouse_typed_order_promotion(snapshots, pin, self.oracle, self.output,
                                 grader=lambda *_: self.fail("graded an invalid bundle"), check_freshness=lambda: True)
            self.assertFalse(self.output.exists())

        oracle = replace(self.oracle, grader_digest="sha256:" + "0" * 64)
        with self.assertRaisesRegex(ReviewFailure, "warehouse_grader_digest_mismatch"):
            staging.stage_warehouse_typed_order_promotion(bundles, candidate, oracle, self.output,
                             grader=lambda *_: self.fail("graded with the wrong grader"), check_freshness=lambda: True)
        with self.assertRaisesRegex(ReviewFailure, "invalid_warehouse_freshness_check"):
            staging.stage_warehouse_typed_order_promotion(bundles, candidate, self.oracle, self.output,
                             grader=lambda *_: self.fail("graded without a freshness check"), check_freshness=None)
        self.assertFalse(self.output.exists())

        def failed(*_):
            raise ReviewFailure("oracle_failed")

        with self.assertRaisesRegex(ReviewFailure, "oracle_failed"):
            staging.stage_warehouse_typed_order_promotion(bundles, candidate, self.oracle, self.output, grader=failed,
                             check_freshness=lambda: self.fail("checked freshness after a failed grade"))
        self.assertFalse(self.output.exists())

        evidence = []
        with self.assertRaisesRegex(ReviewFailure, "warehouse_inputs_advanced"):
            staging.stage_warehouse_typed_order_promotion(bundles, candidate, self.oracle, self.output,
                             grader=lambda *_: evidence.append("graded"), check_freshness=lambda: False)
        self.assertEqual(evidence, ["graded"])
        self.assertFalse(self.output.exists())
