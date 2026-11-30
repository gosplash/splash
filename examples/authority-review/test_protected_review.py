import hashlib
import json
from pathlib import Path
import os
import subprocess
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch


HERE = Path(__file__).resolve().parent
REPO = HERE.parents[1]


class ProtectedReviewTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.tools = TemporaryDirectory()
        cls.addClassCleanup(cls.tools.cleanup)
        cls.binary = Path(cls.tools.name) / "splash"
        subprocess.run(["go", "build", "-o", cls.binary, "./cmd/splash"], cwd=REPO, check=True)

    def setUp(self):
        temporary = TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.repository = self.root / "candidate"
        self.repository.mkdir()
        self.git("init", "-q")
        self.files = {
            "app/main.splash": "module warehouse\nuse inventory\nfn totals() needs DB.read -> Int { return inventory.stock() }\n",
            "app/inventory.splash": "module inventory\nfn stock() needs DB.read -> Int { return 5 }\n",
            "review/baseline.splash": "module approved\nfn main() {}\n",
            "review/contract.json": '{"preserve":["declaredAuthority"]}\n',
            "cmd/splash/main.go": "package main\nfunc main() {}\n",
            ".github/workflows/authority.yml": "name: Candidate workflow\n",
        }
        self.baseline = self.commit(self.files)
        checked = json.loads(subprocess.check_output(
            [self.binary, "check", self.repository / "app/main.splash", "--json"]
        ))
        self.policy = {
            "schemaVersion": 1,
            "candidateRepository": "https://github.com/example/warehouse.git",
            "baselineCommit": self.baseline,
            "baselineAnalysisId": checked["identity"]["analysisId"],
            "sourceRoot": "app",
            "entry": "app/main.splash",
            "preserve": ["declaredAuthority", "publicSignatures"],
            "verifierUrl": "https://github.com/example/releases/download/v1/splash",
            "verifierSha256": hashlib.sha256(self.binary.read_bytes()).hexdigest(),
        }
        self.policy_path = self.root / "protected-policy.json"
        self.policy_path.write_text(json.dumps(self.policy))

    def git(self, *args):
        return subprocess.check_output(
            ["git", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "-C", self.repository, *args],
            stderr=subprocess.PIPE,
        )

    def commit(self, files):
        for name, content in files.items():
            path = self.repository / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(content)
        self.git("add", "--all")
        self.git("commit", "-qm", "fixture")
        return self.git("rev-parse", "HEAD").decode().strip()

    def run_review(self, candidate, binary=None, *, expected_exit=1, objects=None, review_args=()):
        completed = subprocess.run(
            ["python3", "-B", HERE / "protected_review.py", "--policy", self.policy_path,
             "--objects", objects or self.repository / ".git", "--candidate", candidate,
             "--verifier", binary or self.binary, *review_args],
            capture_output=True,
        )
        self.assertEqual(completed.returncode, expected_exit, completed.stderr.decode())
        return json.loads(completed.stdout)

    def test_only_application_sources_are_admitted(self):
        changes = {
            "review/baseline.splash": "module different\nfn main() {}\n",
            "review/contract.json": '{"preserve":[]}',
            "cmd/splash/main.go": "package main\n// Candidate version of the compiler.\nfunc main() {}\n",
            ".github/workflows/authority.yml": "name: Changed candidate workflow\n",
            "review/preservation.json": '{"verdict":"preserved"}',
        }
        for path, contents in changes.items():
            with self.subTest(path=path):
                self.git("reset", "--hard", self.baseline)
                head = self.commit({path: contents})
                report = self.run_review(head)
                self.assertEqual(report["reason"], "out_of_scope_change")
                self.assertEqual(report["paths"], [path])

    def test_legitimate_edit_is_evaluated_and_bound_to_both_commits(self):
        head = self.commit({"app/inventory.splash": self.files["app/inventory.splash"].replace("5", "6")})
        example_policy = json.loads((HERE / "policy.example.json").read_text())
        self.policy["preserve"] = example_policy["preserve"]
        self.policy_path.write_text(json.dumps(self.policy))
        objects = self.root / "objects.git"
        subprocess.run(["git", "init", "-q", "--bare", objects], check=True)
        subprocess.run(["git", "--git-dir", objects, "fetch", "-q", "--no-tags", "--depth=1",
                        self.repository.as_uri(), self.baseline, head], check=True)
        report = self.run_review(head, expected_exit=0, objects=objects)
        self.assertEqual(report["baselineCommit"], self.baseline)
        self.assertEqual(report["candidateCommit"], head)
        self.assertEqual(report["verifierSha256"], self.policy["verifierSha256"])
        self.assertEqual(report["preservation"]["verdict"], "preserved")
        self.assertEqual(
            [row["property"] for row in report["preservation"]["properties"]],
            self.policy["preserve"],
        )

    def test_baseline_capture_must_match_the_protected_identity(self):
        head = self.commit({"app/inventory.splash": self.files["app/inventory.splash"].replace("5", "6")})
        identity = self.policy["baselineAnalysisId"]
        self.policy["baselineAnalysisId"] = identity[:-1] + ("1" if identity[-1] == "0" else "0")
        self.policy_path.write_text(json.dumps(self.policy))
        report = self.run_review(head)
        self.assertEqual(report["verdict"], "indeterminate")
        self.assertEqual(report["reason"], "baseline_identity_mismatch")

    def test_nonregular_source_entries_are_rejected(self):
        source = self.repository / "app/inventory.splash"
        source.unlink()
        source.symlink_to("main.splash")
        head = self.commit({})
        report = self.run_review(head)
        self.assertEqual(report["verdict"], "indeterminate")
        self.assertEqual(report["reason"], "nonregular_source")
        self.assertEqual(report["paths"], ["app/inventory.splash"])

    def test_protected_verifier_digest_is_checked_before_execution(self):
        head = self.commit({"app/inventory.splash": self.files["app/inventory.splash"].replace("5", "7")})
        mismatched = self.root / "different-verifier"
        mismatched.write_text("#!/bin/sh\nexit 0\n")
        os.chmod(mismatched, 0o700)
        self.assertEqual(self.run_review(head, mismatched)["reason"], "verifier_digest_mismatch")

    def test_edits_after_contract_creation_fail_closed(self):
        import protected_review

        head = self.commit({"app/inventory.splash": self.files["app/inventory.splash"].replace("5", "8")})
        invoke = protected_review.invoke

        def edit_snapshot(verifier, *args):
            if args[:2] == ("authority", "preserve"):
                imported = Path(args[3]).parent / "inventory.splash"
                imported.write_text(imported.read_text().replace("8", "9"))
            return invoke(verifier, *args)

        with patch.object(protected_review, "invoke", edit_snapshot):
            report = protected_review.evaluate(self.policy_path, self.repository / ".git", head, self.binary)
        self.assertEqual(report["preservation"]["verdict"], "indeterminate")
        self.assertEqual(report["preservation"]["reason"], "candidate_identity_mismatch")

    def test_changed_application_authority_requires_review(self):
        head = self.commit({"app/inventory.splash": self.files["app/inventory.splash"]
                            + "fn maintenance() needs DB.write {}\n"})
        report = self.run_review(head)
        self.assertEqual(report["verdict"], "review_required")
        changes = report["preservation"]["comparison"]["declaredAuthority"]["changes"]
        self.assertEqual(changes[0]["added"], ["DB.write"])

    def authorize_test_request(self, request, key_name):
        key = self.root / key_name
        subprocess.run(["ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", key], check=True)
        subprocess.run(
            ["ssh-keygen", "-Y", "sign", "-f", key, "-n", "authority-review@gosplash.dev", request],
            capture_output=True, check=True,
        )
        return request.with_suffix(".json.sig"), key.with_suffix(".pub").read_text()

    def reviewable_candidate(self):
        return self.commit({"app/inventory.splash": self.files["app/inventory.splash"]
                            + "fn maintenance() needs DB.write {}\n"})

    def allow_reviewer(self, public_key):
        signers = self.root / "allowed-signers"
        signers.write_text('splash-authority-review namespaces="authority-review@gosplash.dev" ' + public_key)
        return signers

    def test_authorized_review_is_bound_to_the_fresh_comparison(self):
        head = self.reviewable_candidate()
        request = self.root / "request.json"
        pending = self.run_review(head, review_args=("--review-request", request))
        self.assertEqual(pending["verdict"], "review_required")
        payload = json.loads(request.read_bytes())
        self.assertEqual(payload["decision"], "authorize")
        self.assertEqual(payload["candidateRepository"], self.policy["candidateRepository"])
        self.assertEqual(payload["baselineCommit"], self.baseline)
        self.assertEqual(payload["candidateCommit"], head)
        self.assertEqual(payload["baselineAnalysisId"], self.policy["baselineAnalysisId"])
        self.assertEqual(payload["candidateAnalysisId"], pending["preservation"]["head"]["identity"]["analysisId"])
        self.assertEqual(payload["policySha256"], hashlib.sha256(self.policy_path.read_bytes()).hexdigest())
        self.assertEqual(payload["verifierSha256"], self.policy["verifierSha256"])
        self.assertEqual(payload["contractId"], pending["preservation"]["contractId"])
        comparison = json.dumps(pending["preservation"]["comparison"], sort_keys=True, separators=(",", ":")) + "\n"
        self.assertEqual(payload["comparisonSha256"], hashlib.sha256(comparison.encode("ascii")).hexdigest())
        self.assertEqual(set(payload["authorizedChanges"]), {"declaredAuthority", "publicSignatures"})
        self.assertEqual(payload["authorizedChanges"]["declaredAuthority"]["changes"][0]["added"], ["DB.write"])
        signature, public_key = self.authorize_test_request(request, "reviewer")
        signers = self.allow_reviewer(public_key)
        arguments = ("--review-signature", signature, "--allowed-signers", signers)
        accepted = self.run_review(head, expected_exit=0, review_args=arguments)
        self.assertEqual(accepted["verdict"], "authorized")
        self.assertEqual(accepted["preservation"]["verdict"], "review_required")
        self.assertEqual(accepted["reviewRequestSha256"], hashlib.sha256(request.read_bytes()).hexdigest())
        self.assertEqual(accepted["reviewAuthorization"]["signatureSha256"],
                         hashlib.sha256(signature.read_bytes()).hexdigest())

        original_policy = self.policy_path.read_text()
        self.policy_path.write_text(original_policy + "\n")
        changed_policy = self.run_review(head, review_args=arguments)
        self.assertEqual(changed_policy["verdict"], "review_required")
        self.assertEqual(changed_policy["reason"], "invalid_review_signature")
        self.policy_path.write_text(original_policy)

        updated = self.commit({"app/inventory.splash":
                               (self.repository / "app/inventory.splash").read_text().replace("5", "6")})
        rejected = self.run_review(updated, review_args=arguments)
        self.assertEqual(rejected["verdict"], "review_required")
        self.assertEqual(rejected["reason"], "invalid_review_signature")
        self.assertNotIn("reviewAuthorization", rejected)

        self.git("reset", "--hard", head)
        self.git("commit", "--allow-empty", "-qm", "same capture, new commit")
        rerecorded = self.git("rev-parse", "HEAD").decode().strip()
        rejected = self.run_review(rerecorded, review_args=arguments)
        self.assertEqual(rejected["reason"], "invalid_review_signature")

        self.git("reset", "--hard", head)
        unverified = self.commit({"app/main.splash": "module warehouse\nfn untyped() -> Int { return true }\n"})
        no_request = self.root / "unverified.json"
        blocked = self.run_review(unverified, review_args=(*arguments, "--review-request", no_request))
        self.assertEqual(blocked["verdict"], "indeterminate")
        self.assertFalse(no_request.exists())

        signers.write_text("")
        removed_signer = self.run_review(head, review_args=arguments)
        self.assertEqual(removed_signer["verdict"], "review_required")
        self.assertEqual(removed_signer["reason"], "invalid_review_signature")

    def test_signature_requires_an_authorized_key_and_exact_request(self):
        head = self.reviewable_candidate()
        request = self.root / "request.json"
        self.run_review(head, review_args=("--review-request", request))
        original = request.read_bytes()
        unauthorized, _ = self.authorize_test_request(request, "other-reviewer")
        unknown_signature = self.root / "unknown.sig"
        unauthorized.rename(unknown_signature)

        data = json.loads(original)
        data["authorizedChanges"] = {}
        request.write_text(json.dumps(data, sort_keys=True, separators=(",", ":")) + "\n")
        wrong_request, public_key = self.authorize_test_request(request, "reviewer")
        signers = self.allow_reviewer(public_key)
        for signature in (unknown_signature, wrong_request):
            with self.subTest(signature=signature.name):
                report = self.run_review(head, review_args=(
                    "--review-signature", signature, "--allowed-signers", signers,
                ))
                self.assertEqual(report["verdict"], "review_required")
                self.assertEqual(report["reason"], "invalid_review_signature")

    def test_incomplete_selected_property_cannot_be_authorized(self):
        head = self.commit({"app/inventory.splash": self.files["app/inventory.splash"] +
                            "fn maintenance() needs DB.write {}\n"
                            "fn helper(cb: fn() -> Int) -> Int { return cb() }\n"})
        request = self.root / "narrow-request.json"
        self.run_review(head, review_args=("--review-request", request))
        signature, public_key = self.authorize_test_request(request, "reviewer")
        signers = self.allow_reviewer(public_key)

        self.policy["preserve"].append("inferredEffects")
        self.policy_path.write_text(json.dumps(self.policy))
        wider_request = self.root / "wider-request.json"
        report = self.run_review(head, review_args=(
            "--review-request", wider_request, "--review-signature", signature, "--allowed-signers", signers,
        ))
        self.assertEqual(report["verdict"], "indeterminate")
        self.assertEqual(report["preservation"]["reason"], "incomplete_evidence")
        self.assertEqual(report["preservation"]["base"]["verdict"], "verified")
        self.assertEqual(report["preservation"]["head"]["verdict"], "verified")
        self.assertEqual(report["preservation"]["properties"][0]["status"], "changed")
        self.assertFalse(wider_request.exists())
        self.assertNotIn("reviewAuthorization", report)

    def test_module_contract_requires_its_own_review_signature(self):
        head = self.reviewable_candidate()
        entry_request = self.root / "entry.json"
        self.run_review(head, review_args=("--review-request", entry_request))
        entry_signature, reviewer_key = self.authorize_test_request(entry_request, "entry-reviewer")
        signers = self.allow_reviewer(reviewer_key)

        modules = [{"path": "inventory.splash", "module": "inventory"}]
        self.policy.update(schemaVersion=2, modules=modules)
        self.policy_path.write_text(json.dumps(self.policy))
        module_request = self.root / "module.json"
        blocked = self.run_review(head, review_args=(
            "--review-request", module_request, "--review-signature", entry_signature, "--allowed-signers", signers,
        ))
        self.assertEqual(blocked["verdict"], "review_required")
        self.assertEqual(blocked["reason"], "invalid_review_signature")
        request = json.loads(module_request.read_bytes())
        self.assertTrue(request["contractId"].startswith("splash-preservation-contract-v2:sha256:"))
        self.assertEqual(request["modules"], modules)

        subprocess.run(
            ["ssh-keygen", "-Y", "sign", "-f", self.root / "entry-reviewer", "-n",
             "authority-review@gosplash.dev", module_request],
            capture_output=True, check=True,
        )
        authorized = self.run_review(head, expected_exit=0, review_args=(
            "--review-signature", module_request.with_suffix(".json.sig"), "--allowed-signers", signers,
        ))
        self.assertEqual(authorized["verdict"], "authorized")
        self.assertEqual(authorized["preservation"]["modules"],
                         [{"module": modules[0], "basePresent": True, "headPresent": True}])

    def test_success_without_bound_evidence_is_rejected(self):
        import protected_review

        head = self.commit({"app/inventory.splash": self.files["app/inventory.splash"].replace("5", "6")})
        invoke = protected_review.invoke

        def missing_evidence(verifier, *args):
            if args[:2] == ("authority", "preserve"):
                return 0, {"schemaVersion": 1, "verdict": "preserved"}
            return invoke(verifier, *args)

        with patch.object(protected_review, "invoke", missing_evidence):
            report = protected_review.evaluate(self.policy_path, self.repository / ".git", head, self.binary)
        self.assertEqual(report["verdict"], "indeterminate")
        self.assertEqual(report["reason"], "invalid_verifier_result")

    def test_passing_summary_requires_matching_comparison_evidence(self):
        import protected_review

        head = self.commit({"app/inventory.splash": self.files["app/inventory.splash"].replace("5", "6")})
        invoke = protected_review.invoke
        property_name = self.policy["preserve"][0]
        for detail in (None, {"status": "changed", "changes": []}):
            with self.subTest(detail=detail):
                def change_details(verifier, *args):
                    status, result = invoke(verifier, *args)
                    if args[:2] == ("authority", "preserve"):
                        self.assertEqual(status, 0)
                        del result["comparison"][property_name]
                        if detail is not None:
                            result["comparison"][property_name] = detail
                    return status, result

                with patch.object(protected_review, "invoke", change_details):
                    report = protected_review.evaluate(self.policy_path, self.repository / ".git", head, self.binary)
                self.assertEqual(report["verdict"], "indeterminate")
                self.assertEqual(report["reason"], "invalid_verifier_result")


if __name__ == "__main__":
    unittest.main()
