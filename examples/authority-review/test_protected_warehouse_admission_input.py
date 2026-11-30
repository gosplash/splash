import base64
from copy import deepcopy
from io import BytesIO
import json
import subprocess
from tempfile import TemporaryDirectory
from zipfile import ZIP_DEFLATED, ZipFile, ZipInfo

from protected_hosted_warehouse_promotion import create_hosted_warehouse_promotion
from protected_review import ReviewFailure, canonical_json
from protected_warehouse_admission_input import collect_warehouse_admission_input
from test_protected_governed_build import sha256
from test_protected_hosted_warehouse_promotion import HostedWarehousePromotionFixture
from test_protected_warehouse_staging import TRANSCRIPT


RUN = "repos/example/promotion/actions/runs/81"
ARCHIVE = "repos/example/promotion/actions/artifacts/91"


class WarehouseAdmissionInputTests(HostedWarehousePromotionFixture):
    def promotion_fixture(self, *, authorized=False):
        policy, selectors, provider, _ = self.hosted_fixture(authorized=authorized)
        receipt = create_hosted_warehouse_promotion(policy, selectors, self.oracle, self.output,
                                                    provider=provider, grader=self.local_grade)
        self.assertEqual(set(receipt["origins"]), {"read", "commit", "shortage"})
        files = {path.name: path.read_bytes() for path in self.output.iterdir()}
        provider.responses[RUN] = {
            "id": 81, "status": "completed", "conclusion": "success", "run_attempt": 1,
            "event": "workflow_dispatch", "path": ".github/workflows/governed-warehouse-promotion.yml@main",
            "workflow_id": 71, "head_branch": "main", "head_sha": policy["promotionRevision"],
            "repository": {"id": 70}, "head_repository": {"id": 70},
        }
        self.pack(provider, policy, files)
        provider.gets.clear()
        provider.downloads.clear()
        return policy, provider, files

    def pack(self, provider, policy, files):
        stream = BytesIO()
        with ZipFile(stream, "w") as archive:
            for name, data in sorted(files.items()):
                archive.writestr(ZipInfo(name), data, compress_type=ZIP_DEFLATED)
        raw = stream.getvalue()
        provider.archives[ARCHIVE + "/zip"] = raw
        provider.responses[ARCHIVE] = {
            "id": 91, "name": "splash-promoted-warehouse", "expired": False,
            "size_in_bytes": len(raw), "digest": "sha256:" + sha256(raw),
            "workflow_run": {"id": 81, "repository_id": 70, "head_repository_id": 70,
                             "head_branch": "main", "head_sha": policy["promotionRevision"]},
        }

    def test_signed_promotion_archive_reaches_the_empty_path_warehouse_host(self):
        policy, provider, files = self.promotion_fixture(authorized=True)
        result = collect_warehouse_admission_input(policy, 71, 81, 91, provider=provider)
        fields = {"hostedReceipt": "hosted-promotion-receipt.json", "localReceipt": "promotion-receipt.json",
                  "read": "read.spb", "commit": "commit.spb", "shortage": "shortage.spb"}
        self.assertEqual(result.envelope, canonical_json({
            key: base64.b64encode(files[name]).decode("ascii") for key, name in fields.items()
        }))
        self.assertEqual(result.receipt_sha256, sha256(files[fields["hostedReceipt"]]))
        self.assertEqual(provider.downloads, [ARCHIVE + "/zip"])
        for route in (RUN, ARCHIVE, "repos/example/promotion/branches/main", "repos/example/warehouse/branches/integration",
                      *(f"repos/example/authority-{role}/branches/main" for role in policy["roles"])):
            self.assertGreaterEqual(provider.gets.count(route), 2, route)
        with TemporaryDirectory(dir=self.root) as empty:
            executed = subprocess.run([
                self.native_grader, "--promoted-fixture", "--receipt-sha256", result.receipt_sha256,
            ], input=result.envelope, capture_output=True, env={"PATH": ""}, cwd=empty, check=False, timeout=10)
        self.assertEqual((executed.returncode, executed.stdout, executed.stderr), (0, TRANSCRIPT, b""))

    def test_wrong_origin_or_expired_association_fails_before_download(self):
        policy, provider, _ = self.promotion_fixture()
        with self.assertRaisesRegex(ReviewFailure, "invalid_evidence_selector"):
            collect_warehouse_admission_input(policy, 71, True, 91, provider=provider)
        self.assertEqual(provider.gets, [])
        with self.assertRaisesRegex(ReviewFailure, "run_metadata_mismatch"):
            collect_warehouse_admission_input(policy, 72, 81, 91, provider=provider)
        workflow = provider.responses[RUN]["path"]
        provider.responses[RUN]["path"] = ".github/workflows/governed-warehouse-promotion.yml@unrelated"
        with self.assertRaisesRegex(ReviewFailure, "run_metadata_mismatch"):
            collect_warehouse_admission_input(policy, 71, 81, 91, provider=provider)
        provider.responses[RUN]["path"] = workflow
        provider.responses[ARCHIVE]["expired"] = True
        with self.assertRaisesRegex(ReviewFailure, "artifact_metadata_mismatch"):
            collect_warehouse_admission_input(policy, 71, 81, 91, provider=provider)
        provider.responses[ARCHIVE]["expired"] = False
        provider.responses[ARCHIVE]["workflow_run"]["id"] = 82
        with self.assertRaisesRegex(ReviewFailure, "artifact_metadata_mismatch"):
            collect_warehouse_admission_input(policy, 71, 81, 91, provider=provider)
        self.assertEqual(provider.downloads, [])

    def test_incomplete_or_mismatched_promotion_snapshot_returns_no_input(self):
        policy, provider, files = self.promotion_fixture()
        incomplete = dict(files)
        del incomplete["shortage.spb"]
        for members, reason in (
            (incomplete, "invalid_bundle_inventory"),
            (dict(files, **{"read.spb": b" " * (256 * 1024 + 1)}), "invalid_bundle_member"),
            (dict(files, **{"review-request.json": b"additional fixture bytes", "decision.sig": b"additional fixture bytes"}),
             "invalid_bundle_inventory"),
            (dict(files, **{"promotion-receipt.json": files["promotion-receipt.json"] + b"\n"}),
             "warehouse_local_receipt_mismatch"),
        ):
            self.pack(provider, policy, members)
            with self.subTest(reason=reason), self.assertRaisesRegex(ReviewFailure, reason):
                collect_warehouse_admission_input(policy, 71, 81, 91, provider=provider)

        self.pack(provider, policy, files)
        provider.responses[ARCHIVE]["digest"] = "sha256:" + "0" * 64
        with self.assertRaisesRegex(ReviewFailure, "artifact_archive_mismatch"):
            collect_warehouse_admission_input(policy, 71, 81, 91, provider=provider)

    def test_policy_and_reviewer_pins_must_remain_current(self):
        policy, provider, files = self.promotion_fixture()
        changed = deepcopy(policy)
        changed["roles"]["read"]["workflowId"] += 1
        with self.assertRaisesRegex(ReviewFailure, "warehouse_admission_policy_mismatch"):
            collect_warehouse_admission_input(changed, 71, 81, 91, provider=provider)

        outer = json.loads(files["hosted-promotion-receipt.json"])
        outer["origins"]["read"]["reviewRepository"] = policy["roles"]["commit"]["reviewRepository"]
        self.pack(provider, policy, dict(files, **{"hosted-promotion-receipt.json": canonical_json(outer)}))
        with self.assertRaisesRegex(ReviewFailure, "warehouse_admission_origin_mismatch"):
            collect_warehouse_admission_input(policy, 71, 81, 91, provider=provider)

        self.pack(provider, policy, files)
        reviewer = "repos/example/authority-shortage/branches/main"
        provider.responses[reviewer]["commit"]["sha"] = "b" * 40
        with self.assertRaisesRegex(ReviewFailure, "review_revision_mismatch"):
            collect_warehouse_admission_input(policy, 71, 81, 91, provider=provider)

    def test_origin_and_refs_are_rechecked_after_download(self):
        policy, provider, _ = self.promotion_fixture()
        original, download = deepcopy(provider.responses), provider.download
        for route, field, value, reason in (
            ("repos/example/promotion/branches/main", "commit", {"sha": "b" * 40}, "promotion_revision_mismatch"),
            ("repos/example/warehouse/branches/integration", "commit", {"sha": "c" * 40}, "candidate_advanced"),
            ("repos/example/authority-commit/branches/main", "commit", {"sha": "d" * 40}, "review_revision_mismatch"),
            (RUN, "run_attempt", 2, "run_metadata_mismatch"),
            (ARCHIVE, "digest", "sha256:" + "e" * 64, "artifact_metadata_mismatch"),
        ):
            provider.responses = deepcopy(original)

            def advance(*args, **kwargs):
                download(*args, **kwargs)
                provider.responses[route][field] = value

            provider.download = advance
            with self.subTest(reason=reason), self.assertRaisesRegex(ReviewFailure, reason):
                collect_warehouse_admission_input(policy, 71, 81, 91, provider=provider)
