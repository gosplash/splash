from contextlib import redirect_stderr
from io import StringIO
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest

from protected_build import sha256
from protected_review import canonical_json


class HostedWarehouseCLITests(unittest.TestCase):
    def setUp(self):
        temporary = TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.config = self.root / "policy.json"
        self.selectors = self.root / "selectors.json"
        self.transcript = self.root / "transcript.txt"
        self.transcript.write_bytes(b"Warehouse transcript\n")
        self.grader = self.root / "grader"
        self.output = self.root / "output"
        self.policy = {
            "schemaVersion": 1,
            "candidateRepository": "https://github.com/example/warehouse",
            "candidateRepositoryId": 23,
            "candidateRef": "refs/heads/integration",
            "roles": {
                role: {"reviewRepository": f"example/{role}", "reviewRepositoryId": 30 + index,
                       "reviewBranch": "main", "reviewRevision": "b" * 40, "workflowId": 50 + index}
                for index, role in enumerate(("read", "commit", "shortage"))
            },
            "oracle": {
                "image": "python@sha256:" + "0" * 64,
                "graderUrl": "https://github.com/example/splash/releases/download/v1/grader",
                "graderDigest": "sha256:" + "1" * 64,
                "transcriptDigest": "sha256:" + sha256(self.transcript.read_bytes()),
            },
        }
        self.config.write_bytes(canonical_json(self.policy))
        self.selection = {role: {"runId": index + 1, "artifactId": index + 4}
                          for index, role in enumerate(("read", "commit", "shortage"))}
        self.selectors.write_bytes(canonical_json(self.selection))
        self.args = [
            "--config", str(self.config), "--selectors", str(self.selectors), "--grader", str(self.grader),
            "--transcript", str(self.transcript), "--output", str(self.output), "--candidate", "c" * 40,
            "--promotion-repository", "example/promotion", "--promotion-repository-id", "70",
            "--promotion-branch", "main", "--promotion-revision", "d" * 40,
        ]

    def test_bootstrap_supplies_exact_checkout_candidate_and_oracle(self):
        from protected_hosted_warehouse_cli import main

        calls = []

        def promote(policy, selectors, oracle, output):
            calls.append(policy)
            self.assertEqual(policy["promotionRepository"], "example/promotion")
            self.assertEqual(policy["promotionRepositoryId"], 70)
            self.assertEqual(policy["promotionBranch"], "main")
            self.assertEqual(policy["promotionRevision"], "d" * 40)
            self.assertEqual(policy["candidateCommit"], "c" * 40)
            self.assertEqual(policy["roles"], self.policy["roles"])
            self.assertEqual(selectors, self.selection)
            self.assertEqual(oracle.executable, self.grader)
            self.assertEqual(oracle.grader_digest, self.policy["oracle"]["graderDigest"])
            self.assertEqual(oracle.image, self.policy["oracle"]["image"])
            self.assertEqual(oracle.transcript, self.transcript.read_bytes())
            self.assertEqual(output, self.output)

        self.assertEqual(main(self.args, promote=promote), 0)
        self.assertEqual(len(calls), 1)

    def test_changed_transcript_or_self_asserted_revision_never_reaches_promotion(self):
        from protected_hosted_warehouse_cli import main

        def reject(reason):
            with redirect_stderr(StringIO()) as error:
                code = main(self.args, promote=lambda *_: self.fail("invalid bootstrap attempted promotion"))
            self.assertEqual(code, 1)
            self.assertIn(reason, error.getvalue())

        original = self.transcript.read_bytes()
        self.transcript.write_bytes(original + b"change\n")
        reject("warehouse_transcript_digest_mismatch")
        self.transcript.write_bytes(original)
        self.policy["promotionRevision"] = "e" * 40
        self.config.write_bytes(canonical_json(self.policy))
        reject("invalid_hosted_warehouse_configuration")

    def test_typed_order_bootstrap_requires_explicit_mode_and_matching_policy(self):
        from protected_hosted_warehouse_cli import main

        self.policy["schemaVersion"] = 2
        self.policy["roles"] = {"commit": self.policy["roles"]["commit"]}
        self.selection = {"commit": self.selection["commit"]}
        self.config.write_bytes(canonical_json(self.policy))
        self.selectors.write_bytes(canonical_json(self.selection))
        calls = []

        with redirect_stderr(StringIO()) as error:
            code = main(self.args, promote=lambda *_: self.fail("typed order used the legacy bootstrap"))
        self.assertEqual(code, 1)
        self.assertIn("invalid_hosted_warehouse_policy", error.getvalue())
        self.assertEqual(main(self.args + ["--typed-order"], promote=lambda *args: calls.append(args)), 0)
        self.assertEqual(len(calls), 1)
        policy, selectors, _, _ = calls[0]
        self.assertEqual(policy["schemaVersion"], 2)
        self.assertEqual(policy["roles"], self.policy["roles"])
        self.assertEqual(selectors, self.selection)
