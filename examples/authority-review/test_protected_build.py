import hashlib
import json
import os
from pathlib import Path
import platform
import subprocess
from tempfile import TemporaryDirectory
import unittest


HERE = Path(__file__).resolve().parent
REPO = HERE.parents[1]
FIXED_MODULE = b"module splashbuild\n\ngo 1.22\n"
GO_ARCHIVE = os.environ.get("SPLASH_TEST_GO_ARCHIVE")
HAS_NATIVE_TOOLCHAIN = GO_ARCHIVE and platform.system() == "Linux" and platform.machine() == "x86_64"


def sha256(data):
    return hashlib.sha256(data).hexdigest()


class NativeBuildFixture(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        directory = TemporaryDirectory()
        cls.addClassCleanup(directory.cleanup)
        cls.verifier = Path(directory.name) / "splash"
        subprocess.run(["go", "build", "-o", cls.verifier, "./cmd/splash"], cwd=REPO, check=True)

    def setUp(self):
        temp = TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.repository = self.root / "application"
        self.repository.mkdir()
        self.git("init", "-q")
        self.entry = self.repository / "app/main.splash"
        self.entry.parent.mkdir()
        self.entry.write_text('module warehouse\nuse inventory\nfn main() { println(inventory.total()) }\n')
        (self.entry.parent / "inventory.splash").write_text("module inventory\nfn total() -> Int { return 17 }\n")
        self.baseline = self.commit()
        self.checked = json.loads(subprocess.check_output([self.verifier, "check", self.entry, "--json"]))
        self.policy_path = self.root / "policy.json"
        self.policy_path.write_text(json.dumps({
            "schemaVersion": 1,
            "candidateRepository": "https://github.com/example/warehouse",
            "baselineCommit": self.baseline,
            "baselineAnalysisId": self.checked["identity"]["analysisId"],
            "sourceRoot": "app",
            "entry": "app/main.splash",
            "preserve": ["declaredAuthority"],
            "verifierUrl": "https://github.com/example/warehouse/releases/download/v1/splash",
            "verifierSha256": sha256(self.verifier.read_bytes()),
        }))
        self.profile_path = self.root / "native-build.json"
        self.profile_path.write_bytes((HERE / "native-build.example.json").read_bytes())
        self.output = self.root / "bundle"
        self.unapproved_archive = self.root / "unapproved.tar.gz"
        self.unapproved_archive.write_bytes(b"archive control")

    def git(self, *args):
        return subprocess.check_output(
            ["git", "-C", self.repository, "-c", "user.name=Build fixture", "-c",
             "user.email=fixture@example.test", *args], stderr=subprocess.PIPE, text=True,
        ).strip()

    def commit(self):
        self.git("add", "--all")
        self.git("commit", "-qm", "fixture")
        return self.git("rev-parse", "HEAD")

    def assert_blocked(self, result, reason):
        self.assertEqual(result.returncode, 1, (result.stdout, result.stderr))
        self.assertIn(reason.encode(), result.stderr)
        self.assertFalse(self.output.exists())


class NativeBuildTests(NativeBuildFixture):
    def run_builder(self, candidate, *, archive=None, output=None, verifier=None, env=None):
        return subprocess.run([
            "python3", "-B", HERE / "protected_build.py", "--policy", self.policy_path,
            "--profile", self.profile_path, "--objects", self.repository / ".git", "--candidate", candidate,
            "--verifier", verifier or self.verifier, "--go-archive", archive or self.unapproved_archive,
            "--output", output or self.output,
        ], capture_output=True, env=env)

    def test_unpinned_toolchain_is_rejected(self):
        self.assert_blocked(self.run_builder(self.baseline), "go_archive_digest_mismatch")

    def test_changed_candidate_build_inputs_are_rejected(self):
        (self.repository / "go.mod").write_text("module unexpected\n")
        self.assert_blocked(self.run_builder(self.commit()), "out_of_scope_change")

    def test_changed_verifier_is_rejected(self):
        self.assert_blocked(self.run_builder(self.baseline, verifier=self.unapproved_archive), "verifier_digest_mismatch")

    def test_unverified_source_is_rejected_before_build(self):
        self.entry.write_text("module warehouse\nfn main() -> Int { return true }\n")
        self.assert_blocked(self.run_builder(self.commit()), "unverified_capture")

    def test_backend_refusal_is_distinct_from_unverified_source(self):
        self.entry.write_text(
            "module warehouse\nenum State { Ready }\n"
            "fn main() { println(match State.Ready { State.Ready => 42 }) }\n"
        )
        self.assert_blocked(self.run_builder(self.commit()), "source_emission_failed")

    def test_existing_bundle_is_preserved(self):
        self.output.mkdir()
        existing = self.output / "existing"
        existing.write_text("original")
        result = self.run_builder(self.baseline)
        self.assertEqual(result.returncode, 1, (result.stdout, result.stderr))
        self.assertIn(b"build_output_exists", result.stderr)
        self.assertEqual(list(self.output.iterdir()), [existing])
        self.assertEqual(existing.read_text(), "original")

    def test_emission_digest_and_capture_are_checked(self):
        from protected_build import validate_emission
        from protected_review import ReviewFailure

        report = json.loads(subprocess.check_output(
            [self.verifier, "emit", self.entry, "--json", "--executable"]
        ))
        verifier_digest = sha256(self.verifier.read_bytes())
        validate_emission(report, self.checked, verifier_digest)
        for adversary in ("go_bytes", "analysis", "manifest", "compiler"):
            with self.subTest(adversary=adversary):
                changed = json.loads(json.dumps(report))
                if adversary == "go_bytes":
                    changed["artifact"]["source"] += "\n"
                elif adversary == "analysis":
                    changed["verification"]["analysisId"] = "splash-analysis-v1:sha256:" + "0" * 64
                elif adversary == "manifest":
                    changed["artifact"]["artifactId"] = "splash-artifact-v1:sha256:" + "0" * 64
                else:
                    changed["verification"]["compilerDigest"] = "sha256:" + "0" * 64
                with self.assertRaises(ReviewFailure):
                    validate_emission(changed, self.checked, verifier_digest)

    @unittest.skipUnless(HAS_NATIVE_TOOLCHAIN,
                         "native profile needs Linux amd64 and SPLASH_TEST_GO_ARCHIVE")
    def test_pinned_archive_must_report_expected_go_version(self):
        profile = json.loads(self.profile_path.read_bytes())
        profile["goVersion"] = "go9.9.9"
        self.profile_path.write_text(json.dumps(profile))
        self.assert_blocked(self.run_builder(self.baseline, archive=GO_ARCHIVE), "go_toolchain_mismatch")

    @unittest.skipUnless(HAS_NATIVE_TOOLCHAIN,
                         "native profile needs Linux amd64 and SPLASH_TEST_GO_ARCHIVE")
    def test_native_compilation_failure_keeps_bundle_private(self):
        self.entry.write_text("module warehouse\nfn total() -> Int { return 17 }\n")
        self.assert_blocked(self.run_builder(self.commit(), archive=GO_ARCHIVE), "native_compile_failed")

    @unittest.skipUnless(HAS_NATIVE_TOOLCHAIN,
                         "native profile needs Linux amd64 and SPLASH_TEST_GO_ARCHIVE")
    def test_build_receipt_binds_exact_native_bytes_and_inputs(self):
        self.git("checkout", "--detach", self.baseline)
        (self.entry.parent / "inventory.splash").write_text("module inventory\nfn total() -> Int { return 23 }\n")
        candidate = self.commit()
        # The protected recipe must ignore ambient Go flags and workspaces.
        env = dict(os.environ, GOFLAGS="-unrecognized-opt", GOWORK="/fixture/missing.go.work")
        result = self.run_builder(candidate, archive=GO_ARCHIVE, env=env)
        self.assertEqual(result.returncode, 0, (result.stdout, result.stderr))
        self.assertEqual({p.name for p in self.output.iterdir()}, {"main.go", "go.mod", "splash-app", "build-receipt.json"})
        generated = (self.output / "main.go").read_bytes()
        binary = (self.output / "splash-app").read_bytes()
        receipt = json.loads((self.output / "build-receipt.json").read_bytes())
        self.assertEqual(receipt["candidateCommit"], candidate)
        self.assertEqual(receipt["candidateRepository"], "https://github.com/example/warehouse")
        self.assertEqual(receipt["sourcePolicySha256"], sha256(self.policy_path.read_bytes()))
        self.assertEqual(receipt["buildProfileSha256"], sha256(self.profile_path.read_bytes()))
        self.assertEqual(receipt["goSource"]["digest"], "sha256:" + sha256(generated))
        self.assertEqual(receipt["verification"]["compilerDigest"], "sha256:" + sha256(self.verifier.read_bytes()))
        self.assertEqual(receipt["artifact"]["digest"], "sha256:" + sha256(binary))
        self.assertEqual(receipt["artifact"]["size"], len(binary))
        self.assertEqual((self.output / "go.mod").read_bytes(), FIXED_MODULE)
        self.assertEqual(receipt["build"]["moduleFileDigest"], "sha256:" + sha256(FIXED_MODULE))
        self.assertEqual(receipt["build"]["goArchiveSha256"], sha256(Path(GO_ARCHIVE).read_bytes()))
        self.assertEqual(receipt["build"]["environment"]["GOOS"], "linux")
        self.assertEqual(receipt["build"]["environment"]["GOARCH"], "amd64")
        self.assertEqual(receipt["build"]["telemetryMode"], "off")
        self.assertEqual(subprocess.check_output([self.output / "splash-app"]), b"23\n")
        live = json.loads(subprocess.check_output([self.verifier, "emit", self.entry, "--json", "--executable"]))
        self.assertEqual(generated, live["artifact"]["source"].encode("utf-8"))
        self.assertEqual(receipt["verification"], live["verification"])
        receipt_id = receipt.pop("receiptId")
        raw = (json.dumps(receipt, sort_keys=True, separators=(",", ":")) + "\n").encode("ascii")
        self.assertEqual(receipt_id, "splash-native-build-v1:sha256:" + sha256(raw))


if __name__ == "__main__":
    unittest.main()
