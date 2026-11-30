import base64
from dataclasses import replace
import json
import os
from pathlib import Path
import subprocess
from tempfile import TemporaryDirectory
import unittest

from governed_promotion_evidence import verify_governed_bundle
from protected_review import ReviewFailure, canonical_json
from protected_warehouse_staging import CandidatePin, WarehouseOracle, stage_warehouse_promotion
from test_protected_governed_integration import GovernedIntegrationFixture, REVIEW_REPOSITORY, TOOL, sha256
from test_protected_governed_build import REPO


IMAGE = "python@sha256:f0fa218d5b06f9b9235024fa061cde2cb141f726de52134471053d2d9b5324a3"
TRANSCRIPT = br'''warehouse-governed-v1
audit operation inventory.reserve_batch@1
wrong read role: denied; dispatches 0
opening west 2307 = 9; east 1412 = 10
missing per-call read grant: denied; dispatches 0
missing approval: stock [9 10 11]; receipt 0; dispatches 0; audit [denied]
commit: stock [6 6 11]; receipt 1; dispatches 1; audit [approved committed]
commit ordered request [{2307 3} {1412 4}]; VM output "warehouse-governed-v1\nwest\n2307\n3\n230\neast\n1412\n4\n875\nquote\n4190\n0\n1200\n304\n5694\ncommitted\n1\n"
after commit west 2307 = 6; east 1412 = 6
missing per-call write grant: stock [6 6 11]; receipt 1; dispatches 0; audit [denied]
replay: stock [6 6 11]; receipt 1; dispatches 0; audit [denied]
out-of-scope second line: stock [6 6 11]; receipt 1; dispatches 0; audit [denied]
shortage: stock [6 6 11]; receipt 1; dispatches 1; audit [approved insufficient_stock]
shortage ordered request [{2307 2} {1412 8}]; VM output "warehouse-governed-v1\nwest\n2307\n2\n230\neast\n1412\n8\n875\nquote\n7460\n746\n1200\n487\n8401\nno_commit\n"
shortage replay: stock [6 6 11]; receipt 1; dispatches 0; audit [denied]
final west 2307 = 6; east 1412 = 6
'''


class WarehousePublicationTests(unittest.TestCase):
    def test_publish_preserves_an_existing_empty_destination(self):
        from protected_warehouse_staging import publish_release

        with TemporaryDirectory() as temporary:
            root = Path(temporary)
            prepared, output = root / "prepared", root / "output"
            prepared.mkdir()
            (prepared / "receipt.json").write_bytes(b"complete")
            output.mkdir()
            original = output.stat().st_ino

            with self.assertRaisesRegex(ReviewFailure, "warehouse_promotion_output_exists"):
                publish_release(prepared, output)

            self.assertEqual(output.stat().st_ino, original)
            self.assertEqual(list(output.iterdir()), [])
            self.assertEqual((prepared / "receipt.json").read_bytes(), b"complete")
            second = root / "new-output"
            publish_release(prepared, second)
            self.assertFalse(prepared.exists())
            self.assertEqual((second / "receipt.json").read_bytes(), b"complete")


    def test_publish_rejects_a_path_with_embedded_null(self):
        from protected_warehouse_staging import publish_release

        with TemporaryDirectory() as temporary:
            root = Path(temporary)
            prepared = root / "prepared"
            prepared.mkdir()

            with self.assertRaises(ValueError):
                publish_release(prepared, root / "output\0suffix")

            self.assertTrue(prepared.is_dir())
            self.assertFalse((root / "output").exists())


class WarehouseStagingFixture(GovernedIntegrationFixture):
    @classmethod
    def setUpClass(cls):
        super().setUpClass()
        temporary = TemporaryDirectory()
        cls.addClassCleanup(temporary.cleanup)
        root = Path(temporary.name)
        cls.native_grader = root / "native-grader"
        cls.linux_grader = root / "linux-grader"
        for binary, overrides in ((cls.native_grader, {}), (cls.linux_grader, {"GOOS": "linux", "GOARCH": "amd64"})):
            subprocess.run(["go", "build", "-trimpath", "-buildvcs=false", "-o", binary, "./examples/warehouse-governed"],
                           cwd=REPO, env={**os.environ, "CGO_ENABLED": "0", **overrides}, check=True)
        cls.oracle = WarehouseOracle(cls.linux_grader, "sha256:" + sha256(cls.linux_grader.read_bytes()), IMAGE, TRANSCRIPT)

    def verified_snapshots(self):
        bundles = {}
        for role in ("read", "commit", "shortage"):
            self.configure(role + ".splash", TOOL if role == "read" else None)
            revision = self.protect()
            path = self.root / role
            result = self.integrate(self.baseline, revision, output=path)
            self.assertEqual(result.returncode, 0, (result.stdout, result.stderr))
            config = {
                "reviewRepository": REVIEW_REPOSITORY, "reviewRevision": revision,
                "candidateRepository": "https://github.com/example/warehouse", "candidateRef": "refs/heads/integration",
            }
            bundles[role] = verify_governed_bundle(path, config, self.baseline, self.reviewer / ".git")
        return bundles, CandidatePin(config["candidateRepository"], config["candidateRef"], self.baseline)

    def local_grade(self, executable, image, cases, *, arguments=("--artifact-fixture",)):
        self.assertEqual(executable.read_bytes(), self.linux_grader.read_bytes())
        self.assertEqual(image, IMAGE)
        self.assertEqual(len(cases), 1)
        case = cases[0]
        self.assertEqual(case["args"], list(arguments))
        result = subprocess.run([self.native_grader, *case["args"]], input=case["stdin"].encode("ascii"),
                                capture_output=True, cwd=self.root, env={"PATH": ""}, check=False, timeout=10)
        if (result.returncode, result.stdout, result.stderr) != (0, case["stdout"].encode("utf-8"), b""):
            raise ReviewFailure("oracle_failed")

    def assert_staged(self, receipt, staged, bundles, candidate):
        self.assertEqual({path.name for path in staged.iterdir()}, {"read.spb", "commit.spb", "shortage.spb", "promotion-receipt.json"})
        self.assertEqual((staged / "promotion-receipt.json").read_bytes(), canonical_json(receipt))
        for field, expected in (("candidateRepository", candidate.repository),
                                ("candidateRef", candidate.ref), ("candidateCommit", candidate.commit)):
            self.assertEqual(receipt[field], expected)
        self.assertEqual(receipt["oracle"]["graderDigest"], self.oracle.grader_digest)
        self.assertEqual(receipt["oracle"]["image"], IMAGE)
        self.assertEqual(receipt["oracle"]["transcriptDigest"], "sha256:" + sha256(TRANSCRIPT))
        for role, bundle in bundles.items():
            raw = (staged / f"{role}.spb").read_bytes()
            self.assertEqual(raw, bundle.artifact_bytes)
            row = receipt["artifacts"][role]
            self.assertEqual(row["artifact"], dict(bundle.link["artifact"], name=f"{role}.spb"))
            for field in ("integrationId", "buildReceiptId", "verificationId", "reviewRepository", "reviewRevision",
                          "sourcePolicySha256", "signerPolicySha256", "verifierSha256", "buildProfileSha256", "contractId"):
                self.assertEqual(row[field], bundle.link[field])
        unsigned = {key: value for key, value in receipt.items() if key != "promotionId"}
        self.assertEqual(receipt["promotionId"], "splash-governed-warehouse-promotion-v1:sha256:" + sha256(canonical_json(unsigned)))


class WarehouseStagingTests(WarehouseStagingFixture):
    def test_stages_exact_graded_bytes_and_linkage_after_freshness_check(self):
        bundles, candidate = self.verified_snapshots()
        expected_bundles = {role: replace(bundle, link=json.loads(canonical_json(bundle.link))) for role, bundle in bundles.items()}
        evidence = []

        def grade(executable, image, cases):
            expected = {role: base64.b64encode(bundle.artifact_bytes).decode("ascii") for role, bundle in bundles.items()}
            self.assertEqual(cases[0]["stdin"].encode("ascii"), canonical_json(expected))
            self.local_grade(executable, image, cases)
            evidence.append("graded")

        def fresh():
            self.assertEqual(evidence, ["graded"])
            self.assertFalse(self.output.exists())
            bundles["read"].link["artifact"]["selection"]["tool"]["name"] = "changed"
            bundles["shortage"] = bundles["commit"]
            evidence.append("fresh")
            return True

        receipt = stage_warehouse_promotion(bundles, candidate, self.oracle, self.output,
                                            grader=grade, check_freshness=fresh)
        self.assertEqual(evidence, ["graded", "fresh"])
        self.assert_staged(receipt, self.output, expected_bundles, candidate)

    @unittest.skipUnless(os.environ.get("SPLASH_TEST_ORACLE_IMAGE") == IMAGE, "requires the pinned local Docker image")
    def test_pinned_linux_grader_in_the_native_isolation_runner(self):
        bundles, candidate = self.verified_snapshots()
        receipt = stage_warehouse_promotion(bundles, candidate, self.oracle, self.output)
        self.assert_staged(receipt, self.output, bundles, candidate)

    def test_wrong_candidate_role_or_artifact_is_refused_before_grading(self):
        bundles, candidate = self.verified_snapshots()
        entry = self.repository / "app/commit.splash"
        entry.write_text(entry.read_text().replace("2307, 3", "2307, 2"))
        different = replace(candidate, commit=self.commit())
        for snapshots, pin, reason in (
            ({"read": bundles["read"], "commit": bundles["commit"]}, candidate, "warehouse_artifact_inventory_mismatch"),
            (bundles, different, "warehouse_candidate_mismatch"),
            ({**bundles, "commit": bundles["shortage"]}, candidate, "warehouse_artifact_role_mismatch"),
            ({**bundles, "commit": replace(bundles["commit"], artifact_bytes=bundles["shortage"].artifact_bytes)},
             candidate, "warehouse_artifact_mismatch"),
        ):
            with self.subTest(reason=reason), self.assertRaisesRegex(ReviewFailure, reason):
                stage_warehouse_promotion(snapshots, pin, self.oracle, self.output,
                                          grader=lambda *_: self.fail("grading ran before admission"))
            self.assertFalse(self.output.exists())

    def test_wrong_grader_transcript_or_advanced_protected_inputs_leave_no_output(self):
        bundles, candidate = self.verified_snapshots()
        rejected_oracle = replace(self.oracle, grader_digest="sha256:" + "0" * 64)
        with self.assertRaisesRegex(ReviewFailure, "warehouse_grader_digest_mismatch"):
            stage_warehouse_promotion(bundles, candidate, rejected_oracle, self.output,
                                      grader=lambda *_: self.fail("grading ran with the wrong pin"))
        with self.assertRaisesRegex(ReviewFailure, "oracle_failed"):
            stage_warehouse_promotion(bundles, candidate, replace(self.oracle, transcript=TRANSCRIPT + b"unexpected\n"),
                                      self.output, grader=self.local_grade,
                                      check_freshness=lambda: self.fail("freshness checked before a passing grade"))
        evidence = []

        def grade(*args):
            self.local_grade(*args)
            evidence.append("graded")

        def advanced():
            self.assertEqual(evidence, ["graded"])
            (self.reviewer / "allowed_signers").write_text("reviewer changed\n")
            return self.protect() == bundles["shortage"].link["reviewRevision"]

        with self.assertRaisesRegex(ReviewFailure, "warehouse_inputs_advanced"):
            stage_warehouse_promotion(bundles, candidate, self.oracle, self.output, grader=grade, check_freshness=advanced)
        self.assertFalse(self.output.exists())

        self.output.mkdir()
        existing = self.output / "existing.txt"
        existing.write_text("existing output\n")
        with self.assertRaisesRegex(ReviewFailure, "warehouse_promotion_output_exists"):
            stage_warehouse_promotion(bundles, candidate, self.oracle, self.output,
                                      grader=lambda *_: self.fail("grading ran after refusing the output"))
        self.assertEqual(existing.read_text(), "existing output\n")
