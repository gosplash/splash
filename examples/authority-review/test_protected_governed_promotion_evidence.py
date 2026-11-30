import json

from governed_promotion_evidence import verify_governed_bundle
from protected_review import ReviewFailure, canonical_json
from test_protected_governed_build import ORDER_TOOL
from test_protected_governed_integration import GovernedIntegrationFixture, REVIEW_REPOSITORY, TOOL, sha256


class GovernedPromotionEvidenceTests(GovernedIntegrationFixture):
    def test_verifies_typed_order_bound_to_protected_profile_and_candidate(self):
        self.configure("commit_order.splash", ORDER_TOOL, profile=3)
        revision = self.protect()
        result = self.integrate(self.baseline, revision)
        link = self.assert_bundle(result, self.output, self.baseline, revision)
        verified = self.verify(revision)
        raw = verified.artifact_bytes
        self.assertEqual(verified.link, link)
        self.assertEqual(link["artifact"]["profile"], 3)
        self.assertEqual(link["artifact"]["selection"], {"entry": "commit_order.splash", "tool": ORDER_TOOL})
        self.assertEqual((len(raw), sha256(raw)), (
            4266, "e52e0eaf1cd1769b2e3ecf1e4b87bdad77bcfb28f790913dd49b57f8871df384",
        ))

        self.configure("commit_order.splash", ORDER_TOOL, profile=2)
        with self.assertRaisesRegex(ReviewFailure, "invalid_governed_emission"):
            self.verify(self.protect())

    def config(self, revision):
        return {
            "reviewRepository": REVIEW_REPOSITORY,
            "reviewRevision": revision,
            "candidateRepository": "https://github.com/example/warehouse",
            "candidateRef": "refs/heads/integration",
        }

    def verify(self, revision, candidate=None, **overrides):
        config = self.config(revision)
        config.update(overrides)
        return verify_governed_bundle(self.output, config, candidate or self.baseline, self.reviewer / ".git")

    def build_preserved(self, entry="commit.splash", tool=None, *, module=None):
        self.configure(entry, tool)
        if module is not None:
            policy = json.loads(self.policy_path.read_bytes())
            policy.update(schemaVersion=2, modules=[{"path": entry, "module": module}])
            self.policy_path.write_bytes(canonical_json(policy))
        revision = self.protect()
        result = self.integrate(self.baseline, revision)
        self.assertEqual(result.returncode, 0, (result.stdout, result.stderr))
        return revision

    def test_verifies_exact_warehouse_bytes_and_review_identity(self):
        for entry, tool, module in (
            ("read.splash", TOOL, None), ("commit.splash", None, None),
            ("shortage.splash", None, "governed_shortage"),
        ):
            with self.subTest(entry=entry):
                self.output = self.root / entry
                revision = self.build_preserved(entry, tool, module=module)
                (self.reviewer / "governed-build.json").write_text("uncommitted local change")
                verified = self.verify(revision)
                link = json.loads((self.output / "integration-receipt.json").read_bytes())
                artifact = self.output / "application.spb"
                raw = artifact.read_bytes()
                artifact.unlink()
                self.assertEqual(verified.link, link)
                self.assertEqual(verified.artifact_bytes, raw)
                self.assertEqual(link["verdict"], "preserved")
                self.assertEqual(link["artifact"]["digest"], "sha256:" + sha256(raw))
                self.assertEqual(link["artifact"]["selection"].get("tool"), tool)
                self.assertEqual(link["scope"], "modules" if module is not None else "entryClosure")

    def test_current_authorized_decision_requires_current_signers(self):
        candidate = self.changed_warehouse_order()
        self.sign_review(candidate)
        revision = self.protect()
        result = self.integrate(candidate, revision)
        self.assertEqual(result.returncode, 0, (result.stdout, result.stderr))
        self.assertEqual(self.verify(revision, candidate).link["verdict"], "authorized")

        self.signers.write_bytes(b"")
        revoked = self.protect()
        with self.assertRaisesRegex(ReviewFailure, "invalid_review_signature"):
            self.verify(revoked, candidate)

    def test_different_expected_candidate_entry_or_reviewer_revision_is_rejected(self):
        revision = self.build_preserved()
        entry = self.repository / "app/commit.splash"
        entry.write_text(entry.read_text().replace("2307, 3", "2307, 2"))
        different_candidate = self.commit()
        with self.assertRaisesRegex(ReviewFailure, "integration_receipt_mismatch"):
            self.verify(revision, different_candidate)
        with self.assertRaisesRegex(ReviewFailure, "protected_integration_input_mismatch"):
            self.verify(revision, candidateRef="refs/heads/other")
        with self.assertRaisesRegex(ReviewFailure, "protected_integration_input_mismatch"):
            self.verify(revision, candidateRepository="https://github.com/example/other")
        with self.assertRaisesRegex(ReviewFailure, "integration_receipt_mismatch"):
            self.verify(revision, reviewRepository="example/other-reviewer")
        with self.assertRaisesRegex(ReviewFailure, "integration_receipt_mismatch"):
            self.verify(self.protect())
        self.configure("shortage.splash")
        with self.assertRaisesRegex(ReviewFailure, "integration_receipt_mismatch"):
            self.verify(self.protect())

    def test_distinct_valid_warehouse_artifact_does_not_match_receipts(self):
        revision = self.build_preserved()
        first = self.output
        self.output = self.root / "shortage"
        self.build_preserved("shortage.splash")
        replacement = (self.output / "application.spb").read_bytes()
        self.output = first
        artifact = self.output / "application.spb"
        self.assertEqual(artifact.stat().st_size, len(replacement))
        self.assertNotEqual(artifact.read_bytes(), replacement)
        artifact.write_bytes(replacement)
        with self.assertRaisesRegex(ReviewFailure, "invalid_governed_derivation"):
            self.verify(revision)

    def test_bundle_inventory_and_regular_file_limits_are_enforced(self):
        revision = self.build_preserved()
        extra = self.output / "notes.txt"
        extra.write_text("local fixture notes")
        with self.assertRaisesRegex(ReviewFailure, "invalid_bundle_inventory"):
            self.verify(revision)
        extra.unlink()
        review = self.output / "authority-review.json"
        alternate = self.root / review.name
        review.rename(alternate)
        review.symlink_to(alternate)
        with self.assertRaisesRegex(ReviewFailure, "invalid_bundle_member"):
            self.verify(revision)
        review.unlink()
        review.write_bytes(alternate.read_bytes() + b" " * (1024 * 1024))
        with self.assertRaisesRegex(ReviewFailure, "invalid_bundle_member"):
            self.verify(revision)
