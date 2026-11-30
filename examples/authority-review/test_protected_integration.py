import json
import subprocess
from tempfile import TemporaryDirectory
import unittest

from protected_review import canonical_json, evaluate
from test_protected_build import (
    GO_ARCHIVE, HAS_NATIVE_TOOLCHAIN, HERE, NativeBuildFixture, sha256,
)


class ProtectedIntegrationTests(NativeBuildFixture):
    def setUp(self):
        super().setUp()
        self.review_repo = self.root / "reviewer"
        self.review_repo.mkdir()
        self.review_git("init", "-q")
        (self.review_repo / "integration.json").write_text(
            '{"schemaVersion":1,"candidateRef":"refs/heads/integration"}\n'
        )
        (self.review_repo / "native-build.json").write_bytes(self.profile_path.read_bytes())
        self.signers = self.review_repo / "allowed_signers"
        self.signers.write_bytes(b"")
        self.decisions = self.review_repo / "decisions"
        self.decisions.mkdir()
        self.objects = self.repository / ".git"

    def review_git(self, *args):
        return subprocess.check_output(
            ["git", "-C", self.review_repo, "-c", "user.name=Reviewer", "-c",
             "user.email=reviewer@example.test", *args], stderr=subprocess.PIPE, text=True,
        ).strip()

    def commit_review(self):
        (self.review_repo / "policy.json").write_bytes(self.policy_path.read_bytes())
        self.review_git("add", "--all")
        self.review_git("commit", "--allow-empty", "-qm", "protected inputs")
        return self.review_git("rev-parse", "HEAD")

    def run_integration(self, candidate, revision, *, tip=None, archive=None):
        self.git("update-ref", "refs/heads/integration", tip or candidate)
        baseline = json.loads(self.policy_path.read_bytes())["baselineCommit"]
        with TemporaryDirectory(dir=self.root) as temporary:
            subprocess.run(["git", "init", "-q", "--bare", temporary], check=True)
            subprocess.run(
                ["git", "--git-dir", temporary, "fetch", "-q", "--no-tags", "--depth=1",
                 self.repository.as_uri(), baseline, "refs/heads/integration:refs/splash/integration"],
                check=True, capture_output=True,
            )
            return subprocess.run([
                "python3", "-B", HERE / "protected_integration.py",
                "--review-objects", self.review_repo / ".git", "--review-revision", revision,
                "--review-repository", "example/reviewer", "--objects", temporary,
                "--candidate", candidate, "--verifier", self.verifier,
                "--go-archive", archive or self.unapproved_archive, "--output", self.output,
            ], capture_output=True)

    def sign(self, candidate):
        request = self.root / "review-request.json"
        report = evaluate(self.policy_path, self.objects, candidate, self.verifier, request_path=request)
        self.assertEqual(report["verdict"], "review_required")
        changes = report["preservation"]["comparison"]["privilegedReachability"]["changes"]
        self.assertEqual(len(changes), 1)
        change = changes[0]
        self.assertEqual(change["kind"], "added")
        self.assertEqual((change["root"]["module"], change["root"]["name"]), ("inventory", "preview"))
        self.assertEqual((change["target"]["module"], change["target"]["name"]), ("supplier", "plan"))
        key = self.root / "reviewer-key"
        subprocess.run(["ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", key], check=True)
        subprocess.run(
            ["ssh-keygen", "-Y", "sign", "-f", key, "-n", "authority-review@gosplash.dev", request],
            capture_output=True, check=True,
        )
        public_key = key.with_suffix(".pub").read_text()
        self.signers.write_text('splash-authority-review namespaces="authority-review@gosplash.dev" ' + public_key)
        signature = self.decisions / f"{candidate}.sig"
        request.with_suffix(".json.sig").rename(signature)
        return request, signature

    def test_requested_commit_must_equal_fetched_tip_even_with_identical_source(self):
        revision = self.commit_review()
        self.git("commit", "--allow-empty", "-qm", "different commit, same source")
        current_tip = self.git("rev-parse", "HEAD")
        self.assert_blocked(
            self.run_integration(self.baseline, revision, tip=current_tip), "integration_commit_mismatch",
        )

    def test_indeterminate_contract_stops_before_build(self):
        policy = json.loads(self.policy_path.read_bytes())
        policy.update(schemaVersion=2, modules=[{"path": "absent.splash", "module": "absent"}])
        self.policy_path.write_text(json.dumps(policy))
        result = self.run_integration(self.baseline, self.commit_review())
        self.assert_blocked(result, "integration_review_indeterminate")

    def composition(self):
        inventory = self.entry.parent / "inventory.splash"
        supplier = self.entry.parent / "supplier.splash"
        stock = "module inventory\nuse supplier\nfn total() -> Int { return 17 }\n"
        preview = "agent fn preview() needs DB.read -> Int { return "
        plain_supplier = "module supplier\nfn plan() -> Int { return 17 }\n"
        inventory.write_text(stock + preview + "17 }\n")
        supplier.write_text(plain_supplier)
        baseline = self.commit()
        checked = json.loads(subprocess.check_output([self.verifier, "check", self.entry, "--json"]))
        policy = json.loads(self.policy_path.read_bytes())
        policy.update(
            schemaVersion=2, baselineCommit=baseline, baselineAnalysisId=checked["identity"]["analysisId"],
            preserve=["privilegedReachability"], modules=[{"path": "inventory.splash", "module": "inventory"}],
        )
        self.policy_path.write_text(json.dumps(policy))
        inventory.write_text(stock + preview + "supplier.plan() }\n")
        component_a = self.commit()
        self.git("checkout", "-q", "--detach", baseline)
        supplier.write_text(plain_supplier.replace("plan() ", "plan() needs DB.read "))
        component_b = self.commit()
        for component in (component_a, component_b):
            report = evaluate(self.policy_path, self.objects, component, self.verifier)
            self.assertEqual(report["verdict"], "preserved", report)
        self.git("checkout", "-q", "--detach", component_a)
        self.git("cherry-pick", component_b)
        return self.git("rev-parse", "HEAD")

    def test_composition_requires_fresh_review_and_rejects_signature_replay(self):
        combined = self.composition()
        self.assert_blocked(self.run_integration(combined, self.commit_review()), "integration_review_required")
        _, signature = self.sign(combined)

        self.git("commit", "--allow-empty", "-qm", "different integration commit, same source")
        newer = self.git("rev-parse", "HEAD")
        (self.decisions / f"{newer}.sig").write_bytes(signature.read_bytes())
        self.assert_blocked(self.run_integration(newer, self.commit_review()), "invalid_review_signature")

    def assert_bundle(self, completed, candidate, revision, verdict, value):
        self.assertEqual(completed.returncode, 0, (completed.stdout, completed.stderr))
        link = json.loads((self.output / "integration-receipt.json").read_bytes())
        review = json.loads((self.output / "authority-review.json").read_bytes())
        native = json.loads((self.output / "build-receipt.json").read_bytes())
        self.assertEqual(link["candidateCommit"], candidate)
        self.assertEqual(link["candidateRepository"], "https://github.com/example/warehouse")
        self.assertEqual(link["candidateRef"], "refs/heads/integration")
        self.assertEqual(link["reviewRevision"], revision)
        self.assertEqual(link["reviewRepository"], "example/reviewer")
        self.assertEqual(link["verdict"], verdict)
        self.assertEqual(link["contractId"], review["preservation"]["contractId"])
        policy = json.loads(self.policy_path.read_bytes())
        self.assertEqual(link["preserve"], policy["preserve"])
        self.assertEqual(link["scope"], "modules" if "modules" in policy else "entryClosure")
        self.assertEqual(link.get("modules"), policy.get("modules"))
        self.assertEqual(link["comparisonSha256"], sha256(canonical_json(review["preservation"]["comparison"])))
        self.assertEqual(link["candidateAnalysisId"], native["verification"]["analysisId"])
        self.assertEqual(link["baselineAnalysisId"], review["preservation"]["base"]["identity"]["analysisId"])
        self.assertEqual(link["buildReceiptId"], native["receiptId"])
        self.assertEqual(link["sourcePolicySha256"], native["sourcePolicySha256"])
        self.assertEqual(link["buildProfileSha256"], native["buildProfileSha256"])
        self.assertEqual(review["verdict"], verdict)
        self.assertEqual(link["verifierSha256"], review["verifierSha256"])
        names = {"main.go", "go.mod", "splash-app", "build-receipt.json", "authority-review.json"}
        if verdict == "authorized":
            names |= {"review-request.json", "decision.sig"}
        self.assertEqual(set(link["files"]), names)
        self.assertEqual({file.name for file in self.output.iterdir()}, names | {"integration-receipt.json"})
        for name, digest in link["files"].items():
            self.assertEqual(digest, "sha256:" + sha256((self.output / name).read_bytes()))
        self.assertEqual(link["files"]["splash-app"], native["artifact"]["digest"])
        self.assertEqual(subprocess.check_output([self.output / "splash-app"]), value)
        from promotion_evidence import verify_bundle

        config = {
            "reviewRevision": revision, "reviewRepository": "example/reviewer",
            "candidateRepository": link["candidateRepository"], "candidateRef": "refs/heads/integration",
        }
        self.assertEqual(
            verify_bundle(self.output, config, candidate, self.review_repo / ".git", self.root / "promotion-controls"),
            link,
        )
        identity = link.pop("integrationId")
        self.assertEqual(identity, "splash-integration-v1:sha256:" + sha256(canonical_json(link)))
        return link, review

    @unittest.skipUnless(HAS_NATIVE_TOOLCHAIN, "native integration needs Linux amd64 and SPLASH_TEST_GO_ARCHIVE")
    def test_preserving_integration_uses_the_exact_protected_git_revision(self):
        (self.entry.parent / "inventory.splash").write_text("module inventory\nfn total() -> Int { return 29 }\n")
        candidate = self.commit()
        revision = self.commit_review()
        self.signers.write_bytes(b"uncommitted reviewer edit\n")
        link, _ = self.assert_bundle(
            self.run_integration(candidate, revision, archive=GO_ARCHIVE), candidate, revision, "preserved", b"29\n",
        )
        self.assertEqual(link["signerPolicySha256"], sha256(b""))

    @unittest.skipUnless(HAS_NATIVE_TOOLCHAIN, "native integration needs Linux amd64 and SPLASH_TEST_GO_ARCHIVE")
    def test_authorized_integration_binds_fresh_composition_decision(self):
        combined = self.composition()
        request, signature = self.sign(combined)
        revision = self.commit_review()
        link, review = self.assert_bundle(
            self.run_integration(combined, revision, archive=GO_ARCHIVE), combined, revision, "authorized", b"17\n",
        )
        self.assertEqual(review["preservation"]["verdict"], "review_required")
        self.assertEqual(link["reviewRequestSha256"], sha256(request.read_bytes()))
        self.assertEqual(link["reviewSignatureSha256"], sha256(signature.read_bytes()))
        self.assertEqual(link["signerPolicySha256"], sha256(self.signers.read_bytes()))
        self.assertEqual((self.output / "review-request.json").read_bytes(), request.read_bytes())
        self.assertEqual((self.output / "decision.sig").read_bytes(), signature.read_bytes())


if __name__ == "__main__":
    unittest.main()
