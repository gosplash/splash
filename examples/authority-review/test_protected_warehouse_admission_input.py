import base64
from contextlib import redirect_stderr
from copy import deepcopy
from dataclasses import replace
from io import BytesIO, StringIO
import json
import subprocess
from tempfile import TemporaryDirectory
from unittest.mock import patch
from zipfile import ZIP_DEFLATED, ZipFile, ZipInfo

from protected_hosted_warehouse_promotion import (
    create_hosted_warehouse_promotion, create_hosted_warehouse_typed_order_promotion,
)
from protected_review import ReviewFailure, canonical_json
from protected_warehouse_admission_input import (
    collect_warehouse_admission_input, collect_warehouse_typed_order_admission_input, main,
)
from test_protected_governed_build import FIXTURE, REPO, sha256
from test_protected_hosted_warehouse_promotion import HostedWarehousePromotionFixture
from test_protected_warehouse_staging import TRANSCRIPT


RUN = "repos/example/promotion/actions/runs/81"
ARCHIVE = "repos/example/promotion/actions/artifacts/91"


class WarehouseAdmissionInputTests(HostedWarehousePromotionFixture):
    def promotion_fixture(self, *, authorized=False, typed_order=False):
        policy, selectors, provider, _ = self.hosted_fixture(authorized=authorized, typed_order=typed_order)
        if typed_order:
            oracle = replace(self.oracle, transcript=(FIXTURE / "testdata" / "typed-order-oracle.txt").read_bytes())
            receipt = create_hosted_warehouse_typed_order_promotion(
                policy, selectors, oracle, self.output, provider=provider, grader=self.grade_typed_order,
            )
            self.assertEqual(set(receipt["origins"]), {"commit"})
        else:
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

    def grade_typed_order(self, *args):
        self.local_grade(*args, arguments=("--typed-order-fixture",))

    def pack(self, provider, policy, files):
        stream = BytesIO()
        with ZipFile(stream, "w") as archive:
            for name, data in sorted(files.items()):
                archive.writestr(ZipInfo(name), data, compress_type=ZIP_DEFLATED)
        raw = stream.getvalue()
        provider.archives[ARCHIVE + "/zip"] = raw
        artifact_name = ("splash-promoted-warehouse-typed-order" if policy["schemaVersion"] == 2
                         else "splash-promoted-warehouse")
        provider.responses[ARCHIVE] = {
            "id": 91, "name": artifact_name, "expired": False,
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

    def test_typed_order_returns_exact_three_file_snapshot_and_raw_receipt_pin(self):
        policy, provider, files = self.promotion_fixture(typed_order=True)
        fields = {"hostedReceipt": "hosted-promotion-receipt.json", "localReceipt": "promotion-receipt.json",
                  "commit": "commit.spb"}
        self.assertEqual(set(files), set(fields.values()))
        result = collect_warehouse_typed_order_admission_input(policy, 71, 81, 91, provider=provider)
        self.assertEqual(result.envelope, canonical_json({
            key: base64.b64encode(files[name]).decode("ascii") for key, name in fields.items()
        }))
        self.assertEqual(result.receipt_sha256, sha256(files[fields["hostedReceipt"]]))
        self.assertEqual(provider.downloads, [ARCHIVE + "/zip"])
        for route in (RUN, ARCHIVE, "repos/example/promotion/branches/main", "repos/example/warehouse/branches/integration",
                      "repos/example/authority-commit/branches/main"):
            self.assertGreaterEqual(provider.gets.count(route), 2, route)
        self.assertFalse(any("authority-read" in route or "authority-shortage" in route for route in provider.gets))

        # The outer ID uses canonical JSON. The independently returned pin
        # covers the archived bytes, including any JSON whitespace.
        files[fields["hostedReceipt"]] = b" " + files[fields["hostedReceipt"]]
        self.pack(provider, policy, files)
        raw = collect_warehouse_typed_order_admission_input(policy, 71, 81, 91, provider=provider)
        self.assertNotEqual(raw.receipt_sha256, result.receipt_sha256)
        self.assertEqual(raw.receipt_sha256, sha256(files[fields["hostedReceipt"]]))
        self.assertEqual(base64.b64decode(json.loads(raw.envelope)["hostedReceipt"]), files[fields["hostedReceipt"]])

    def test_supervisor_stages_exact_envelope_and_separate_target(self):
        policy, provider, files = self.promotion_fixture(typed_order=True)
        policy_path = self.root / "supervisor-policy.json"
        policy_path.write_bytes(canonical_json(policy))
        output = self.root / "admitted"
        args = ["--policy", str(policy_path), "--workflow-id", "71", "--run-id", "81",
                "--artifact-id", "91", "--output", str(output)]
        with patch("protected_warehouse_admission_input.GitHub", return_value=provider):
            with redirect_stderr(StringIO()) as diagnostic, self.assertRaises(SystemExit) as error:
                main([*args, "--workflow-id", "72"])
            self.assertEqual(error.exception.code, 1)
            self.assertIn("run_metadata_mismatch", diagnostic.getvalue())
            self.assertFalse(output.exists())
            self.assertEqual(provider.downloads, [])

            main(args)
            expected = {
                "hostedReceipt": "hosted-promotion-receipt.json", "localReceipt": "promotion-receipt.json",
                "commit": "commit.spb",
            }
            envelope = canonical_json({
                field: base64.b64encode(files[name]).decode("ascii") for field, name in expected.items()
            })
            target = {
                "role": "commit", "receiptSha256": sha256(files[expected["hostedReceipt"]]),
                "artifactSha256": sha256(files[expected["commit"]]),
            }
            self.assertEqual(set(path.name for path in output.iterdir()), {"envelope.json", "target.json"})
            self.assertEqual((output / "envelope.json").read_bytes(), envelope)
            self.assertEqual((output / "target.json").read_bytes(), canonical_json(target))
            self.assertEqual(output.stat().st_mode & 0o077, 0)

            with redirect_stderr(StringIO()), self.assertRaises(SystemExit):
                main(args)
            self.assertEqual((output / "envelope.json").read_bytes(), envelope)
            self.assertEqual((output / "target.json").read_bytes(), canonical_json(target))

    def test_typed_collector_output_admits_the_exact_go_runtime(self):
        policy, provider, files = self.promotion_fixture(typed_order=True)
        result = collect_warehouse_typed_order_admission_input(policy, 71, 81, 91, provider=provider)
        worker = self.root / "typed-admission-worker"
        subprocess.run([
            "go", "build", "-trimpath", "-o", worker, "./examples/warehouse-governed/testdata/typed-admission-worker",
        ], cwd=REPO, check=True)
        artifact_digest = sha256(files["commit.spb"])
        expected = f"commit\n{result.receipt_sha256}\n{artifact_digest}\n".encode("ascii")
        with TemporaryDirectory(dir=self.root) as empty:
            for pin, code, stdout in ((result.receipt_sha256, 0, expected), ("0" * 64, 1, b"")):
                admitted = subprocess.run([worker, pin], input=result.envelope, capture_output=True,
                                          env={"PATH": ""}, cwd=empty, check=False, timeout=10)
                self.assertEqual((admitted.returncode, admitted.stdout), (code, stdout), admitted.stderr)

    def test_typed_order_rejects_other_policy_origin_and_archive_shapes(self):
        policy, provider, files = self.promotion_fixture(typed_order=True)
        with self.assertRaisesRegex(ReviewFailure, "invalid_hosted_warehouse_policy"):
            collect_warehouse_admission_input(policy, 71, 81, 91, provider=provider)
        with self.assertRaisesRegex(ReviewFailure, "invalid_hosted_warehouse_policy"):
            collect_warehouse_typed_order_admission_input(dict(policy, schemaVersion=1), 71, 81, 91, provider=provider)
        self.assertEqual(provider.gets, [])

        for route, field, value, reason in (
            (RUN, "workflow_id", 72, "run_metadata_mismatch"),
            (RUN, "head_repository", {"id": 23}, "run_metadata_mismatch"),
            (RUN, "run_attempt", 2, "run_metadata_mismatch"),
            (ARCHIVE, "name", "splash-promoted-warehouse", "artifact_metadata_mismatch"),
            (ARCHIVE, "size_in_bytes", 1024 * 1024, "artifact_metadata_mismatch"),
        ):
            original = provider.responses[route][field]
            provider.responses[route][field] = value
            with self.subTest(field=field), self.assertRaisesRegex(ReviewFailure, reason):
                collect_warehouse_typed_order_admission_input(policy, 71, 81, 91, provider=provider)
            provider.responses[route][field] = original
        self.assertEqual(provider.downloads, [])

        for members, reason in (
            ({name: data for name, data in files.items() if name != "commit.spb"}, "invalid_bundle_inventory"),
            (dict(files, **{"shortage.spb": files["commit.spb"]}), "invalid_bundle_inventory"),
            (dict(files, **{"commit.spb": b"a" * (256 * 1024 + 1)}), "invalid_bundle_member"),
        ):
            self.pack(provider, policy, members)
            with self.subTest(reason=reason), self.assertRaisesRegex(ReviewFailure, reason):
                collect_warehouse_typed_order_admission_input(policy, 71, 81, 91, provider=provider)

    def test_typed_order_binds_namespaced_receipts_and_exact_artifact(self):
        policy, provider, files = self.promotion_fixture(typed_order=True)

        def update_files(change_local=None, change_outer=None, *, artifact=None):
            local = json.loads(files["promotion-receipt.json"])
            outer = json.loads(files["hosted-promotion-receipt.json"])
            if change_local is not None:
                change_local(local)
                payload = {key: value for key, value in local.items() if key != "promotionId"}
                local["promotionId"] = "splash-governed-warehouse-typed-order-promotion-v1:sha256:" + sha256(canonical_json(payload))
            local_bytes = canonical_json(local)
            outer.update(localPromotionId=local["promotionId"], localReceiptSha256=sha256(local_bytes))
            if change_outer is not None:
                change_outer(outer)
            payload = {key: value for key, value in outer.items() if key != "hostedPromotionId"}
            outer["hostedPromotionId"] = "splash-hosted-warehouse-typed-order-promotion-v1:sha256:" + sha256(canonical_json(payload))
            return {
                "commit.spb": files["commit.spb"] if artifact is None else artifact,
                "promotion-receipt.json": local_bytes, "hosted-promotion-receipt.json": canonical_json(outer),
            }

        outer = json.loads(files["hosted-promotion-receipt.json"])
        outer["hostedPromotionId"] = outer["hostedPromotionId"].replace("typed-order-", "")
        local = json.loads(files["promotion-receipt.json"])
        wrong_local_id = local["promotionId"].replace("typed-order-", "")
        for members, reason in (
            (dict(files, **{"hosted-promotion-receipt.json": canonical_json(outer)}), "warehouse_hosted_promotion_identity_mismatch"),
            (dict(files, **{"promotion-receipt.json": files["promotion-receipt.json"] + b"\n"}), "warehouse_local_receipt_mismatch"),
            (update_files(change_outer=lambda receipt: receipt.update(localPromotionId=wrong_local_id)), "warehouse_local_promotion_identity_mismatch"),
            (update_files(change_outer=lambda receipt: receipt["origins"]["commit"].update(
                integrationId="splash-governed-vm-integration-v1:sha256:" + "e" * 64)), "warehouse_admission_origin_mismatch"),
            (update_files(change_outer=lambda receipt: receipt["origins"]["commit"].update(runId=True)),
             "warehouse_admission_origin_mismatch"),
            (update_files(change_local=lambda receipt: receipt.update(schemaVersion=2)),
             "warehouse_local_promotion_identity_mismatch"),
            (update_files(change_local=lambda receipt: receipt["oracle"].update(kind="warehouse-governed-artifact-fixture")),
             "invalid_warehouse_oracle"),
            (update_files(change_local=lambda local: local["artifacts"]["commit"]["artifact"].update(profile=2)),
             "warehouse_typed_order_artifact_mismatch"),
            (update_files(change_local=lambda local: local["artifacts"]["commit"]["artifact"]["selection"]["tool"].update(name="other")),
             "warehouse_typed_order_artifact_mismatch"),
            (update_files(change_local=lambda local: local["artifacts"]["commit"]["artifact"].update(
                artifactId="splash-governed-vm-artifact-v1:sha256:" + "d" * 64)), "warehouse_typed_order_artifact_mismatch"),
            (update_files(artifact=files["commit.spb"][:-1]), "warehouse_typed_order_artifact_mismatch"),
        ):
            self.pack(provider, policy, members)
            with self.subTest(reason=reason), self.assertRaisesRegex(ReviewFailure, reason):
                collect_warehouse_typed_order_admission_input(policy, 71, 81, 91, provider=provider)

    def test_typed_order_rechecks_candidate_review_and_promotion_after_snapshot(self):
        policy, provider, _ = self.promotion_fixture(typed_order=True)
        original, download = deepcopy(provider.responses), provider.download
        for route, key, value, reason in (
            ("repos/example/warehouse/branches/integration", "commit", {"sha": "a" * 40}, "candidate_advanced"),
            ("repos/example/authority-commit/branches/main", "commit", {"sha": "b" * 40}, "review_revision_mismatch"),
            ("repos/example/promotion/branches/main", "commit", {"sha": "c" * 40}, "promotion_revision_mismatch"),
            (ARCHIVE, "digest", "sha256:" + "d" * 64, "artifact_metadata_mismatch"),
        ):
            provider.responses = deepcopy(original)

            def advance(*args, **kwargs):
                download(*args, **kwargs)
                provider.responses[route][key] = value

            provider.download = advance
            with self.subTest(reason=reason), self.assertRaisesRegex(ReviewFailure, reason):
                collect_warehouse_typed_order_admission_input(policy, 71, 81, 91, provider=provider)
