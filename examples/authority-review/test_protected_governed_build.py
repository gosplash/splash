import copy
import hashlib
import json
from pathlib import Path
import shutil
import subprocess
from tempfile import TemporaryDirectory
import unittest


HERE = Path(__file__).resolve().parent
REPO = HERE.parents[1]
FIXTURE = REPO / "examples" / "warehouse-governed"
ORDER_TOOL = {"path": "commit_order.splash", "module": "governed_order", "name": "commit_order"}


def sha256(data):
    return hashlib.sha256(data).hexdigest()


class GovernedBuildFixture(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        temporary = TemporaryDirectory()
        cls.addClassCleanup(temporary.cleanup)
        cls.verifier = Path(temporary.name) / "splash"
        subprocess.run(["go", "build", "-trimpath", "-o", cls.verifier, "./cmd/splash"], cwd=REPO, check=True)
        cls.verifier_digest = sha256(cls.verifier.read_bytes())

    def setUp(self):
        temporary = TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.repository = self.root / "candidate"
        self.repository.mkdir()
        self.git("init", "-q")
        application = self.repository / "app"
        application.mkdir()
        for source in FIXTURE.glob("*.splash"):
            shutil.copyfile(source, application / source.name)
        self.baseline = self.commit()
        self.policy_path = self.root / "policy.json"
        self.profile_path = self.root / "governed-build.json"
        self.output = self.root / "bundle"

    def git(self, *args):
        return subprocess.check_output(
            ["git", "-C", self.repository, "-c", "user.name=Build fixture", "-c",
             "user.email=fixture@example.test", *args], text=True, stderr=subprocess.PIPE,
        ).strip()

    def commit(self):
        self.git("add", "--all")
        self.git("commit", "-qm", "fixture")
        return self.git("rev-parse", "HEAD")

    def configure(self, name, tool=None, *, profile=2):
        entry = f"app/{name}"
        self.checked = json.loads(subprocess.check_output(
            [self.verifier, "check", self.repository / entry, "--json"],
        ))
        self.policy_path.write_text(json.dumps({
            "schemaVersion": 1,
            "candidateRepository": "https://github.com/example/warehouse",
            "baselineCommit": self.baseline,
            "baselineAnalysisId": self.checked["identity"]["analysisId"],
            "sourceRoot": "app",
            "entry": entry,
            "preserve": ["declaredAuthority"],
            "verifierUrl": "https://github.com/example/splash/releases/download/v1/splash",
            "verifierSha256": self.verifier_digest,
        }))
        self.profile_path.write_text(json.dumps({
            "schemaVersion": 1, "formatVersion": 1, "profile": profile, "tool": tool,
        }))

    def build(self, candidate=None, output=None):
        return subprocess.run([
            "python3", "-B", HERE / "protected_governed_build.py",
            "--policy", self.policy_path, "--profile", self.profile_path,
            "--objects", self.repository / ".git", "--candidate", candidate or self.baseline,
            "--verifier", self.verifier, "--output", output or self.output,
        ], capture_output=True, check=False)


class GovernedBuildTests(GovernedBuildFixture):
    def test_batch_tool_profile_requires_a_tool_and_matches_its_executable_shape(self):
        for entry, tool, reason in (
            ("commit.splash", None, b"invalid_governed_build_profile"),
            ("read.splash", {"path": "read.splash", "module": "governed_read", "name": "stock"},
             b"governed_emission_failed"),
        ):
            with self.subTest(entry=entry):
                self.configure(entry, tool, profile=3)
                result = self.build()
                self.assertEqual(result.returncode, 1, (result.stdout, result.stderr))
                self.assertIn(reason, result.stderr)
                self.assertFalse(self.output.exists())

    def test_real_warehouse_artifacts_produce_bound_receipts(self):
        for entry, tool, size, digest in (
            ("read.splash", {"path": "read.splash", "module": "governed_read", "name": "stock"}, 648,
             "1bddc65adf8db8ceb5956a81d38b0404974360f5d09c3e91e3e088e1092d0995"),
            ("commit.splash", None, 4143, "5c614a4a14ac81697600960c8210a9ae5fcc67bfdf49c27456374f82fd03ee42"),
            ("shortage.splash", None, 4143, "5d3a32e045c3adf3752d47dc1e3fe617f31277bfd28d08af5c5b61d9eab05ff0"),
        ):
            with self.subTest(entry=entry):
                self.configure(entry, tool)
                output = self.root / entry
                result = self.build(output=output)
                self.assertEqual(result.returncode, 0, (result.stdout, result.stderr))
                self.assertEqual({file.name for file in output.iterdir()}, {"application.spb", "build-receipt.json"})
                raw = (output / "application.spb").read_bytes()
                self.assertEqual((len(raw), sha256(raw)), (size, digest))
                receipt_raw = (output / "build-receipt.json").read_bytes()
                receipt = json.loads(receipt_raw)
                self.assertEqual(receipt["candidateCommit"], self.baseline)
                self.assertEqual(receipt["entry"], f"app/{entry}")
                self.assertEqual(receipt["sourcePolicySha256"], sha256(self.policy_path.read_bytes()))
                self.assertEqual(receipt["buildProfileSha256"], sha256(self.profile_path.read_bytes()))
                self.assertEqual(receipt["verification"]["compilerDigest"], "sha256:" + self.verifier_digest)
                self.assertEqual(receipt["verification"]["analysisId"], self.checked["identity"]["analysisId"])
                self.assertEqual(receipt["artifact"]["digest"], "sha256:" + digest)
                self.assertEqual(receipt["artifact"]["size"], size)
                selection = {"entry": entry}
                if tool is not None:
                    selection["tool"] = tool
                self.assertEqual(receipt["artifact"]["selection"], selection)
                self.assertEqual(receipt_raw, (json.dumps(receipt, sort_keys=True, ensure_ascii=True,
                                                          separators=(",", ":")) + "\n").encode())
                tag = receipt.pop("receiptId")
                unsigned = (json.dumps(receipt, sort_keys=True, ensure_ascii=True, separators=(",", ":")) + "\n").encode()
                self.assertEqual(tag, "splash-governed-vm-build-v1:sha256:" + sha256(unsigned))

    def test_identical_captures_in_distinct_commits_have_distinct_receipts(self):
        self.configure("commit.splash")
        first = self.build()
        self.assertEqual(first.returncode, 0, (first.stdout, first.stderr))
        self.git("commit", "--allow-empty", "-qm", "unchanged capture")
        candidate = self.git("rev-parse", "HEAD")
        second_output = self.root / "next"
        second = self.build(candidate=candidate, output=second_output)
        self.assertEqual(second.returncode, 0, (second.stdout, second.stderr))
        baseline = json.loads((self.output / "build-receipt.json").read_bytes())
        candidate_receipt = json.loads((second_output / "build-receipt.json").read_bytes())
        self.assertEqual(baseline["verification"], candidate_receipt["verification"])
        self.assertEqual(baseline["artifact"], candidate_receipt["artifact"])
        self.assertEqual(candidate_receipt["candidateCommit"], candidate)
        self.assertNotEqual(baseline["receiptId"], candidate_receipt["receiptId"])

    def test_independent_identity_and_size_checks_use_protected_inputs(self):
        from protected_governed_build import load_governed_profile, validate_governed_emission
        from protected_review import ReviewFailure

        entry = "app/commit.splash"
        self.configure("commit.splash")
        profile, _ = load_governed_profile(self.profile_path)
        report = json.loads(subprocess.check_output(
            [self.verifier, "emit-governed-vm", self.repository / entry],
        ))
        validate_governed_emission(report, self.checked, self.verifier_digest, entry, profile)
        for record, field, value in (
            ("verification", "compilerDigest", "sha256:" + "0" * 64),
            ("verification", "sourceId", "splash-source-v1:sha256:" + "0" * 64),
            ("artifact", "artifactId", "splash-governed-vm-artifact-v1:sha256:" + "0" * 64),
            ("artifact", "digest", "sha256:" + "0" * 64),
            ("artifact", "size", True),
        ):
            with self.subTest(field=field):
                other = copy.deepcopy(report)
                other[record][field] = value
                with self.assertRaises(ReviewFailure):
                    validate_governed_emission(other, self.checked, self.verifier_digest, entry, profile)
        with self.assertRaises(ReviewFailure):
            validate_governed_emission(report, self.checked, self.verifier_digest, "app/shortage.splash", profile)

    def test_failed_or_existing_build_publishes_no_new_bytes(self):
        self.configure("read.splash", {"path": "read.splash", "module": "governed_read", "name": "unknown"})
        result = self.build()
        self.assertEqual(result.returncode, 1, (result.stdout, result.stderr))
        self.assertIn(b"governed_emission_failed", result.stderr)
        self.assertFalse(self.output.exists())
        self.output.mkdir()
        marker = self.output / "existing"
        marker.write_bytes(b"original")
        result = self.build()
        self.assertEqual(result.returncode, 1, (result.stdout, result.stderr))
        self.assertIn(b"build_output_exists", result.stderr)
        self.assertEqual(list(self.output.iterdir()), [marker])
        self.assertEqual(marker.read_bytes(), b"original")


if __name__ == "__main__":
    unittest.main()
