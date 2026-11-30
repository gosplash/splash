import json
import subprocess

from protected_review import REVIEW_NAMESPACE, REVIEW_PRINCIPAL, ReviewFailure, canonical_json, evaluate, load_policy
from test_protected_governed_build import HERE, GovernedBuildFixture, sha256


REVIEW_REPOSITORY = "example/reviewer"
TOOL = {"path": "read.splash", "module": "governed_read", "name": "stock"}


class GovernedIntegrationFixture(GovernedBuildFixture):
    def setUp(self):
        super().setUp()
        self.provision_reviewer("reviewer")

    def provision_reviewer(self, name):
        self.reviewer = self.root / name
        self.reviewer.mkdir()
        self.review_git("init", "-q")
        (self.reviewer / "integration.json").write_bytes(canonical_json({
            "schemaVersion": 1, "candidateRef": "refs/heads/integration",
        }))
        self.signers = self.reviewer / "allowed_signers"
        self.signers.write_bytes(b"")
        self.decisions = self.reviewer / "decisions"
        self.decisions.mkdir()

    def review_git(self, *args):
        return subprocess.check_output([
            "git", "-C", self.reviewer, "-c", "user.name=Review fixture", "-c",
            "user.email=reviewer@example.test", *args,
        ], text=True, stderr=subprocess.PIPE).strip()

    def protect(self):
        for file in (self.policy_path, self.profile_path):
            (self.reviewer / file.name).write_bytes(file.read_bytes())
        self.review_git("add", "--all")
        self.review_git("commit", "--allow-empty", "-qm", "protected inputs")
        return self.review_git("rev-parse", "HEAD")

    def integrate(self, candidate, revision, *, tip=None, output=None, review_repository=REVIEW_REPOSITORY):
        self.git("update-ref", "refs/splash/integration", tip or candidate)
        return subprocess.run([
            "python3", "-B", HERE / "protected_governed_integration.py",
            "--review-objects", self.reviewer / ".git", "--review-revision", revision,
            "--review-repository", review_repository, "--objects", self.repository / ".git",
            "--candidate", candidate, "--verifier", self.verifier, "--output", output or self.output,
        ], capture_output=True, check=False)

    def assert_rejected(self, result, reason):
        self.assertEqual(result.returncode, 1, (result.stdout, result.stderr))
        self.assertIn(reason.encode(), result.stderr)
        self.assertFalse(self.output.exists())

    def assert_bundle(self, result, output, candidate, revision, *, verdict="preserved"):
        self.assertEqual(result.returncode, 0, (result.stdout, result.stderr))
        link_raw = (output / "integration-receipt.json").read_bytes()
        link = json.loads(link_raw)
        build = json.loads((output / "build-receipt.json").read_bytes())
        review = json.loads((output / "authority-review.json").read_bytes())
        policy = json.loads(self.policy_path.read_bytes())
        identity = review["preservation"]["head"]["identity"]
        self.assertEqual(link["verdict"], verdict)
        self.assertEqual(review["verdict"], verdict)
        self.assertEqual(link["candidateRef"], "refs/heads/integration")
        self.assertEqual(link["candidateRepository"], policy["candidateRepository"])
        self.assertEqual(link["candidateCommit"], candidate)
        self.assertEqual(link["candidateAnalysisId"], identity["analysisId"])
        self.assertEqual(link["candidateSourceId"], identity["sourceId"])
        self.assertEqual(link["baselineCommit"], self.baseline)
        self.assertEqual(link["baselineAnalysisId"], policy["baselineAnalysisId"])
        self.assertEqual(link["reviewRepository"], REVIEW_REPOSITORY)
        self.assertEqual(link["reviewRevision"], revision)
        self.assertEqual(link["entry"], policy["entry"])
        self.assertEqual(link["scope"], "modules" if "modules" in policy else "entryClosure")
        self.assertEqual(link.get("modules"), policy.get("modules"))
        self.assertEqual(link["preserve"], policy["preserve"])
        self.assertEqual(link["contractId"], review["preservation"]["contractId"])
        self.assertEqual(link["comparisonSha256"], sha256(canonical_json(review["preservation"]["comparison"])))
        self.assertEqual(link["sourcePolicySha256"], sha256(self.policy_path.read_bytes()))
        self.assertEqual(link["buildProfileSha256"], sha256(self.profile_path.read_bytes()))
        self.assertEqual(link["verifierSha256"], self.verifier_digest)
        self.assertEqual(link["verificationId"], build["verification"]["verificationId"])
        self.assertEqual(link["buildReceiptId"], build["receiptId"])
        self.assertEqual(link["artifact"], build["artifact"])
        self.assertEqual(link["artifact"]["kind"], "splash-vm-governed-bytecode")
        self.assertEqual(link["artifact"]["name"], "application.spb")
        names = {"application.spb", "build-receipt.json", "authority-review.json"}
        if verdict == "authorized":
            names |= {"review-request.json", "decision.sig"}
        self.assertEqual(set(link["files"]), names)
        self.assertEqual({path.name for path in output.iterdir()}, names | {"integration-receipt.json"})
        for name in names:
            self.assertEqual(link["files"][name], "sha256:" + sha256((output / name).read_bytes()))
        self.assertEqual(link_raw, canonical_json(link))
        unsigned = {k: v for k, v in link.items() if k != "integrationId"}
        self.assertEqual(link["integrationId"], "splash-governed-vm-integration-v1:sha256:" + sha256(canonical_json(unsigned)))
        return link

    def changed_warehouse_order(self):
        self.configure("commit.splash")
        entry = self.repository / "app/commit.splash"
        text = entry.read_text()
        call = "order.fulfill(2307, 3, 1412, 4)"
        self.assertEqual(text.count(call), 1)
        entry.write_text(text.replace(call, "reserve_order()") + f"\nfn reserve_order() needs DB.write {{\n    {call}\n}}\n")
        return self.commit()

    def sign_review(self, candidate):
        request = self.root / "request.json"
        check = evaluate(self.policy_path, self.repository / ".git", candidate, self.verifier, request_path=request)
        self.assertEqual(check["verdict"], "review_required", check)
        key = self.root / "reviewer-key"
        subprocess.run(["ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", key], check=True)
        subprocess.run(["ssh-keygen", "-Y", "sign", "-f", key, "-n", REVIEW_NAMESPACE, request],
                       capture_output=True, check=True)
        self.signers.write_text(f'{REVIEW_PRINCIPAL} namespaces="{REVIEW_NAMESPACE}" ' + key.with_suffix(".pub").read_text())
        signature = self.decisions / f"{candidate}.sig"
        request.with_suffix(".json.sig").rename(signature)
        return request, signature


class GovernedIntegrationTests(GovernedIntegrationFixture):
    def test_real_warehouse_tool_and_batches_use_exact_reviewer_commit(self):
        for entry, tool, size, digest in (
            ("read.splash", TOOL, 648, "1bddc65adf8db8ceb5956a81d38b0404974360f5d09c3e91e3e088e1092d0995"),
            ("commit.splash", None, 4143, "5c614a4a14ac81697600960c8210a9ae5fcc67bfdf49c27456374f82fd03ee42"),
            ("shortage.splash", None, 4143, "5d3a32e045c3adf3752d47dc1e3fe617f31277bfd28d08af5c5b61d9eab05ff0"),
        ):
            with self.subTest(entry=entry):
                self.configure(entry, tool)
                if entry == "shortage.splash":
                    policy = json.loads(self.policy_path.read_bytes())
                    policy.update(schemaVersion=2, modules=[{"path": entry, "module": "governed_shortage"}])
                    self.policy_path.write_bytes(canonical_json(policy))
                revision = self.protect()
                # The working tree is immaterial even if the protected input file is different there.
                (self.reviewer / "governed-build.json").write_bytes(b"{}")
                output = self.root / entry
                link = self.assert_bundle(self.integrate(self.baseline, revision, output=output), output, self.baseline, revision)
                self.assertEqual(link["artifact"]["size"], size)
                self.assertEqual(link["artifact"]["digest"], "sha256:" + digest)
                selection = {"entry": entry}
                if tool is not None:
                    selection["tool"] = tool
                self.assertEqual(link["artifact"]["selection"], selection)

    def test_same_capture_in_two_commits_requires_distinct_linkage(self):
        self.configure("commit.splash")
        revision = self.protect()
        first = self.assert_bundle(self.integrate(self.baseline, revision), self.output, self.baseline, revision)
        self.git("commit", "--allow-empty", "-qm", "same source at a different revision")
        candidate = self.git("rev-parse", "HEAD")
        other = self.root / "second"
        second = self.assert_bundle(self.integrate(candidate, revision, output=other), other, candidate, revision)
        for key in ("candidateSourceId", "candidateAnalysisId", "verificationId", "artifact"):
            self.assertEqual(first[key], second[key])
        for key in ("candidateCommit", "buildReceiptId", "integrationId"):
            self.assertNotEqual(first[key], second[key])
        self.output = self.root / "different-pin"
        self.assert_rejected(self.integrate(self.baseline, revision, tip=candidate), "integration_commit_mismatch")

    def test_link_rejects_a_different_build_receipt_profile_or_artifact(self):
        from protected_governed_build import load_governed_profile
        from protected_governed_integration import link_governed_build

        self.configure("commit.splash")
        revision = self.protect()
        expected = self.assert_bundle(self.integrate(self.baseline, revision), self.output, self.baseline, revision)
        policy, _ = load_policy(self.policy_path)
        profile, profile_digest = load_governed_profile(self.profile_path)
        review = json.loads((self.output / "authority-review.json").read_bytes())

        def link(selected_profile_digest):
            return link_governed_build(self.output, review, policy, profile, selected_profile_digest,
                                       REVIEW_REPOSITORY, revision, expected["candidateRef"], sha256(b""))

        self.assertEqual(link(profile_digest), expected)
        self.profile_path.write_bytes(self.profile_path.read_bytes() + b"\n")
        _, changed_digest = load_governed_profile(self.profile_path)
        with self.assertRaisesRegex(ReviewFailure, "review_build_mismatch"):
            link(changed_digest)
        self.configure("commit.splash")
        self.git("commit", "--allow-empty", "-qm", "same source at a different revision")
        other = self.root / "other-commit"
        result = self.build(candidate=self.git("rev-parse", "HEAD"), output=other)
        self.assertEqual(result.returncode, 0, (result.stdout, result.stderr))
        receipt = self.output / "build-receipt.json"
        original = receipt.read_bytes()
        receipt.write_bytes((other / receipt.name).read_bytes())
        with self.assertRaisesRegex(ReviewFailure, "review_build_mismatch"):
            link(profile_digest)
        receipt.write_bytes(original)

        self.configure("shortage.splash")
        shortage = self.root / "shortage-build"
        result = self.build(output=shortage)
        self.assertEqual(result.returncode, 0, (result.stdout, result.stderr))
        artifact = self.output / "application.spb"
        artifact.write_bytes((shortage / artifact.name).read_bytes())
        with self.assertRaisesRegex(ReviewFailure, "invalid_governed_derivation"):
            link(profile_digest)

    def test_fresh_signed_review_for_a_changed_warehouse_declaration(self):
        candidate = self.changed_warehouse_order()
        before = self.protect()
        self.assert_rejected(self.integrate(candidate, before), "integration_review_required")
        request, signature = self.sign_review(candidate)
        revision = self.protect()
        link = self.assert_bundle(self.integrate(candidate, revision), self.output, candidate, revision, verdict="authorized")
        self.assertEqual(link["reviewRequestSha256"], sha256(request.read_bytes()))
        self.assertEqual(link["reviewSignatureSha256"], sha256(signature.read_bytes()))
        self.assertEqual(link["signerPolicySha256"], sha256(self.signers.read_bytes()))
        self.output = self.root / "revoked"
        self.signers.write_bytes(b"")
        self.assert_rejected(self.integrate(candidate, self.protect()), "invalid_review_signature")
