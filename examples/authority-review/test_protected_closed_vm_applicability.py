"""Exercise the read-only assessment with committed inputs and hosted receipts."""

from copy import deepcopy
import json
from pathlib import Path
import shutil
import sys
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch
from zipfile import ZIP_DEFLATED, ZipFile

from protected_closed_vm import CASE_ID
from protected_closed_vm_hosted import PREPARATION_ENVELOPE, WORKFLOW_PATH, WORKER_REPOSITORY
from protected_promotion import GitHub
from protected_review import ReviewFailure, canonical_json
from test_protected_closed_vm import digest, replace_proposal, simulate_worker
import test_protected_closed_vm_hosted as hosted
from test_protected_closed_vm_hosted import CANDIDATE, GIT_REF, REPOSITORY_ID, REVIEWER, RepositoryAPI


RUN_IDS = (701, 702)
ARTIFACT_IDS = (801, 802)
WORKFLOW_ID = 905
CANDIDATE_ID = 56


class EvidenceAPI(RepositoryAPI):
    def __init__(self, fixture, revision, current):
        super().__init__(revision)
        self.fixture = fixture
        self.current = current
        self.archives = {}
        self.metadata = {}

    def get(self, route):
        if route in self.metadata:
            return deepcopy(self.metadata[route])
        if route == "repos/example/source":
            return {"id": CANDIDATE_ID, "full_name": "example/source"}
        if route == "repos/example/source/branches/integration":
            return {"name": "integration", "commit": {"sha": self.current}}
        if "/actions/" in route:
            raise ReviewFailure("github_evidence_unavailable")
        return super().get(route)

    def download(self, route, destination, *, limit):
        shutil.copyfile(self.archives[route], destination)

    def capture_review(self, policy, workspace):
        return self.fixture.reviewer / ".git"


class ApplicabilityTests(unittest.TestCase):
    def setUp(self):
        from protected_closed_vm_applicability import EvidencePin, assess

        self.Pin = EvidencePin
        self.assess = assess
        self.fixture = hosted.HostedShadowTests()
        self.fixture.setUp()
        self.addCleanup(self.fixture.doCleanups)
        self.revision = self.fixture.review_context()["revision"]
        self.policy = {
            "schemaVersion": 1, "reviewRepository": REVIEWER, "reviewRepositoryId": REPOSITORY_ID,
            "reviewBranch": "main", "reviewRevision": self.revision, "workflowId": WORKFLOW_ID,
            "candidateRepository": CANDIDATE, "candidateRepositoryId": CANDIDATE_ID,
        }
        self.policy_path = self.fixture.root / "applicability.json"
        self.policy_path.write_bytes(canonical_json(self.policy))
        self.archive_changes = {}

    def capture_public(self, destination, repository, *selectors, reason):
        original = self.fixture.worker if repository == WORKER_REPOSITORY else self.fixture.objects
        self.fixture.git(self.fixture.root, "clone", "--quiet", "--bare", original, destination)

    def capture_run(self, index, source, *, runner=simulate_worker, preparation=False):
        from protected_closed_vm import run_preparation, run_shadow
        from protected_closed_vm_hosted import run_hosted

        if source is None:
            self.fixture.source_path.unlink()
        else:
            self.fixture.source_path.write_bytes(source)
        (self.fixture.candidate / "outside.txt").write_text(f"outside checkout change {index}")
        candidate = self.fixture.commit(self.fixture.candidate)
        self.fixture.git(self.fixture.objects, "fetch", "--quiet", self.fixture.candidate, f"+{candidate}:{GIT_REF}")
        run, artifact = RUN_IDS[index], ARTIFACT_IDS[index]
        context = {
            **self.context,
            "run": {"id": run, "attempt": 1},
        }
        bundle = self.fixture.root / f"run-{run}"

        api = RepositoryAPI(self.revision)
        handle = self.Pin(candidate, run, artifact)
        if preparation:
            api.run = self.run_metadata(index, handle, preparation=True)
        with (
            patch("protected_closed_vm_hosted.provision_candidate", return_value=self.fixture.objects),
            patch("protected_closed_vm_hosted.provision_worker", side_effect=self.fixture.bootstrap_worker),
            patch("protected_closed_vm_hosted.provision_image"),
            patch("protected_closed_vm_hosted.run_shadow",
                  side_effect=lambda *args, **kwargs: run_shadow(*args, **kwargs, runner=runner)),
            patch("protected_closed_vm_hosted.run_preparation",
                  side_effect=lambda *args, **kwargs: run_preparation(*args, **kwargs, runner=runner)),
        ):
            run_hosted(self.fixture.reviewer / ".git", context, candidate, bundle, provider=api,
                       mode="prepare_only" if preparation else "shadow")
        return handle, bundle

    def package(self, index, pin, bundle, *, preparation=False):
        archive_path = self.fixture.root / f"artifact-{pin.artifact_id}.zip"
        contents = {path.name: path.read_bytes() for path in bundle.iterdir()}
        if index in self.archive_changes:
            self.archive_changes[index](contents)
        with ZipFile(archive_path, "w", compression=ZIP_DEFLATED) as archive:
            for name, data in sorted(contents.items()):
                archive.writestr(name, data)
        route = f"repos/{REVIEWER}/actions/artifacts/{pin.artifact_id}"
        archive = archive_path.read_bytes()
        self.api.archives[route + "/zip"] = archive_path
        self.api.metadata[route] = {
            "id": pin.artifact_id, "name": "splash-closed-vm-preparation" if preparation else "splash-closed-vm-shadow",
            "expired": False,
            "size_in_bytes": len(archive), "digest": digest(archive), "created_at": f"2026-11-30T00:0{index}:10Z",
            "workflow_run": {"id": pin.run_id, "repository_id": REPOSITORY_ID,
                             "head_repository_id": REPOSITORY_ID, "head_branch": "main",
                             "head_sha": self.revision},
        }
        self.api.metadata[f"repos/{REVIEWER}/actions/runs/{pin.run_id}"] = self.run_metadata(
            index, pin, preparation=preparation,
        )

    def run_metadata(self, index, pin, *, preparation=False):
        title = "Closed VM preparation" if preparation else "Closed VM shadow"
        return {
            "id": pin.run_id, "status": "completed", "conclusion": "success", "run_attempt": 1,
            "event": "workflow_dispatch", "path": WORKFLOW_PATH, "workflow_id": WORKFLOW_ID,
            "head_branch": "main", "head_sha": self.revision, "repository": {"id": REPOSITORY_ID},
            "head_repository": {"id": REPOSITORY_ID}, "display_title": f"{title} · {pin.candidate}",
            "run_number": index + 50, "created_at": f"2026-11-30T00:0{index}:00Z",
            "run_started_at": f"2026-11-30T00:0{index}:01Z", "updated_at": f"2026-11-30T00:0{index}:15Z",
        }

    def evidence(self, before=b"module verification_probe\nfn main() { println(42) }\n",
                 after=None, *, prior_runner=simulate_worker, current_runner=None,
                 preparation=False, absent_current=False):
        if current_runner is None:
            if preparation:
                from test_protected_closed_vm_preparation import simulate_preparation

                current_runner = simulate_preparation
            else:
                current_runner = simulate_worker
        self.context = {
            "repository": REVIEWER, "repositoryId": REPOSITORY_ID, "branch": "main",
            "revision": self.revision, "workflow": WORKFLOW_PATH,
        }
        (self.prior, prior_bundle) = self.capture_run(0, before, runner=prior_runner)
        current_source = None if absent_current else (before if after is None else after)
        (self.current, current_bundle) = self.capture_run(
            1, current_source, runner=current_runner, preparation=preparation,
        )
        self.api = EvidenceAPI(self.fixture, self.revision, self.current.candidate)
        self.package(0, self.prior, prior_bundle)
        self.package(1, self.current, current_bundle, preparation=preparation)

    def report(self, *, prior=None, current=None, prospective=False):
        with patch("protected_closed_vm_applicability.fetch_public", side_effect=self.capture_public):
            options = {"current_preparation": True} if prospective else {}
            return self.assess(self.policy_path, prior or self.prior, current or self.current,
                               provider=self.api, **options)

    def assert_fresh(self, report, reason):
        self.assertEqual(report["status"], "fresh_replay_required", report)
        self.assertEqual(report["reason"], reason, report)
        self.assertIs(report["ordinaryFullCIRequired"], True)

    def test_distinct_candidate_commits_can_repeat_a_previously_required_pass(self):
        self.evidence()
        report = self.report()
        self.assertEqual(report["status"], "applicable", report)
        self.assertEqual(report["schemaVersion"], 1)
        self.assertEqual(report["mode"], "shadow")
        self.assertIs(report["ordinaryFullCIRequired"], True)
        self.assertEqual(report, self.report())
        case, = report["cases"]
        self.assertEqual(case["caseId"], CASE_ID)
        self.assertNotEqual(self.prior.candidate, self.current.candidate)
        for side, pin in (("prior", self.prior), ("current", self.current)):
            self.assertEqual(case[side]["commit"], pin.candidate)
            self.assertEqual(case[side]["proposalDecision"], "required")
            self.assertEqual(case[side]["replayStatus"], "passed")

    def test_equal_output_with_changed_staged_source_needs_fresh_replay(self):
        self.evidence(after=b"module verification_probe\nfn main() { println(7 * 6) }\n")
        self.assert_fresh(self.report(), "candidate_closed_inputs_changed")

    def test_equal_source_with_changed_bytecode_needs_fresh_replay(self):
        def change_bytecode(*args):
            simulate_worker(*args)
            other = digest(b"different bytecode")
            replace_proposal(
                args[-2], lambda proposal: proposal["candidate"].update(bytecodeDigest=other),
                change_replay=lambda replay: replay["candidate"].update(bytecodeDigest=other),
            )

        self.evidence(current_runner=change_bytecode)
        self.assert_fresh(self.report(), "candidate_closed_inputs_changed")

    def test_failed_current_literal_stays_visible(self):
        self.evidence(after=b"module verification_probe\nfn main() { println(41) }\n")
        report = self.report()
        self.assert_fresh(report, "current_literal_not_passed")
        self.assertEqual(report["cases"][0]["current"]["replayStatus"], "failed")
        self.assertEqual(report["cases"][0]["current"]["literalGrade"], "mismatch")

    def test_failed_prior_literal_cannot_be_reused(self):
        self.evidence(before=b"module verification_probe\nfn main() { println(41) }\n")
        report = self.report()
        self.assert_fresh(report, "prior_literal_not_passed")
        self.assertEqual(report["cases"][0]["prior"]["replayStatus"], "failed")
        self.assertEqual(report["cases"][0]["current"]["replayStatus"], "failed")

    def test_unavailable_worker_result_cannot_be_reused(self):
        def unavailable(*args):
            raise ReviewFailure("worker_execution_unavailable")

        self.evidence(prior_runner=unavailable, current_runner=unavailable)
        report = self.report()
        self.assert_fresh(report, "prior_shadow_unavailable")
        self.assertEqual(report["cases"][0]["current"]["replayStatus"], "unavailable")
        self.assertEqual(report["cases"][0]["current"]["replayReason"], "worker_execution_unavailable")

    def test_mandatory_obligation_stays_on_fresh_path(self):
        self.fixture.profile["mandatory"] = True
        self.revision = self.fixture.review_context()["revision"]
        self.policy_path.write_bytes(canonical_json({**self.policy, "reviewRevision": self.revision}))
        self.evidence()
        self.assert_fresh(self.report(), "mandatory_obligation")

    def test_swapped_artifact_and_out_of_order_runs_are_rejected(self):
        self.evidence()
        cloned = deepcopy(self.api.metadata[f"repos/{REVIEWER}/actions/artifacts/{self.current.artifact_id}"])
        self.api.metadata[f"repos/{REVIEWER}/actions/artifacts/803"] = {**cloned, "id": 803}
        swapped = self.report(prior=self.Pin(self.prior.candidate, self.prior.run_id, 803))
        self.assert_fresh(swapped, "prior_artifact_metadata_mismatch")
        self.assertEqual(swapped["cases"][0]["current"]["replayStatus"], "passed")
        run = self.api.metadata[f"repos/{REVIEWER}/actions/runs/{self.prior.run_id}"]
        with patch.dict(run, {"run_number": 52}):
            self.assert_fresh(self.report(), "run_order_mismatch")
        with patch.dict(run, {"updated_at": "2026-11-30T00:01:10Z"}):
            self.assert_fresh(self.report(), "run_order_mismatch")

    def test_current_dispatch_must_follow_prior_completion_even_if_queued(self):
        self.evidence()
        run = self.api.metadata[f"repos/{REVIEWER}/actions/runs/{self.current.run_id}"]
        for queued_at in ("2026-11-30T00:00:12Z", "2026-11-30T00:00:15Z"):
            with self.subTest(queued_at=queued_at), patch.dict(run, {"created_at": queued_at}):
                self.assert_fresh(self.report(), "run_order_mismatch")

    def test_artifact_must_exist_by_run_completion(self):
        self.evidence()
        artifact = self.api.metadata[f"repos/{REVIEWER}/actions/artifacts/{self.prior.artifact_id}"]
        with patch.dict(artifact, {"created_at": "2026-11-30T00:00:22Z"}):
            self.assert_fresh(self.report(), "prior_artifact_metadata_mismatch")

    def test_stale_review_tip_or_candidate_head_each_require_fresh_replay(self):
        self.evidence()
        with patch.object(self.api, "revision", "f" * 40):
            self.assert_fresh(self.report(), "review_revision_mismatch")
        with patch.object(self.api, "current", self.prior.candidate):
            self.assert_fresh(self.report(), "candidate_commit_mismatch")

    def test_protected_context_is_rechecked_after_artifact_reads(self):
        self.evidence()
        download = self.api.download

        def advance(*args, **kwargs):
            download(*args, **kwargs)
            self.api.revision = "f" * 40

        with patch.object(self.api, "download", side_effect=advance):
            self.assert_fresh(self.report(), "review_revision_mismatch")

    def test_run_must_be_bound_to_candidate_and_exact_review_revision(self):
        self.evidence()
        run = self.api.metadata[f"repos/{REVIEWER}/actions/runs/{self.prior.run_id}"]
        for key, value in (("display_title", f"Closed VM shadow · {self.current.candidate}"),
                           ("head_sha", "f" * 40), ("run_attempt", 2), ("run_attempt", True),
                           ("path", WORKFLOW_PATH + "@unprotected")):
            with self.subTest(key=key), patch.dict(run, {key: value}):
                self.assert_fresh(self.report(), "prior_run_metadata_mismatch")

    def test_archive_bytes_and_flat_inventory_are_verified(self):
        self.archive_changes[0] = lambda data: data.update({"unsafe/extra": b"unlisted"})
        self.evidence()
        self.assert_fresh(self.report(), "prior_invalid_shadow_inventory")
        route = f"repos/{REVIEWER}/actions/artifacts/{self.prior.artifact_id}"
        self.api.metadata[route]["digest"] = digest(b"not the downloaded archive")
        self.assert_fresh(self.report(), "prior_artifact_archive_mismatch")

    def test_receipt_and_git_capture_must_agree_even_when_archive_is_authentic(self):
        def alter_receipt(contents):
            receipt = json.loads(contents["shadow-receipt.json"])
            receipt["snapshots"]["candidate"]["source"]["digest"] = digest(b"another source")
            contents["shadow-receipt.json"] = canonical_json(receipt)
            preparation = json.loads(contents["preparation.json"])
            preparation["files"]["shadow-receipt.json"] = digest(contents["shadow-receipt.json"])
            contents["preparation.json"] = canonical_json(preparation)

        self.archive_changes[0] = alter_receipt
        self.evidence()
        self.assert_fresh(self.report(), "prior_shadow_snapshot_mismatch")

    def test_unbound_receipt_bytes_are_rejected(self):
        self.archive_changes[0] = lambda data: data.update({"shadow-receipt.json": data["shadow-receipt.json"] + b"\n"})
        self.evidence()
        self.assert_fresh(self.report(), "prior_shadow_file_digest_mismatch")

    def test_ledger_bytes_must_match_receipt_and_execution_digest(self):
        def alter_replay(contents):
            contents["replay.json"] += b"\n"
            preparation = json.loads(contents["preparation.json"])
            preparation["files"]["replay.json"] = digest(contents["replay.json"])
            contents["preparation.json"] = canonical_json(preparation)

        self.archive_changes[0] = alter_replay
        self.evidence()
        self.assert_fresh(self.report(), "prior_shadow_receipt_mismatch")

    def test_preparation_worker_tree_must_be_authoritative(self):
        def alter_worker_tree(contents):
            preparation = json.loads(contents["preparation.json"])
            preparation["inputs"]["worker"]["sourceTree"] = "f" * 40
            contents["preparation.json"] = canonical_json(preparation)

        self.archive_changes[0] = alter_worker_tree
        self.evidence()
        self.assert_fresh(self.report(), "prior_shadow_environment_mismatch")


    def assert_prospective(self, report, preparation_status):
        self.assertEqual(report["mode"], "prospective")
        self.assertIs(report["fullReplayRequired"], True)
        self.assertIs(report["ordinaryFullCIRequired"], True)
        current = report["cases"][0]["current"]
        self.assertTrue({"replayStatus", "literalGrade", "replayReason", "outputDigest"}.isdisjoint(current))
        self.assertEqual(current["preparationStatus"], preparation_status)
        return current

    def test_prospective_reuses_prior_pass_only_as_hypothetical_match(self):
        self.evidence(preparation=True)
        report = self.report(prospective=True)
        self.assertEqual(report["status"], "applicable", report)
        current = self.assert_prospective(report, "ready")
        self.assertEqual(current["admission"], "admitted")
        self.assertEqual(current["commit"], self.current.candidate)
        case = report["cases"][0]
        self.assertEqual(case["prior"]["replayStatus"], "passed")
        self.assertEqual(case["prior"]["baselineReplay"]["status"], "passed")
        self.assertNotEqual(case["prior"]["commit"], current["commit"])
        self.assertEqual(report, self.report(prospective=True))

    def test_prospective_changed_source_requires_replay_even_with_ready_preparation(self):
        self.evidence(after=b"module verification_probe\nfn main() { println(7 * 6) }\n", preparation=True)
        report = self.report(prospective=True)
        self.assert_fresh(report, "candidate_closed_inputs_changed")
        self.assert_prospective(report, "ready")

    def test_current_ready_cannot_make_a_failed_prior_candidate_applicable(self):
        self.evidence(before=b"module verification_probe\nfn main() { println(41) }\n", preparation=True)
        report = self.report(prospective=True)
        self.assert_fresh(report, "prior_literal_not_passed")
        self.assert_prospective(report, "ready")
        self.assertEqual(report["cases"][0]["prior"]["replayStatus"], "failed")

    def test_current_ready_cannot_make_a_failed_prior_base_applicable(self):
        self.fixture.source_path.write_bytes(b"module verification_probe\nfn main() { println(41) }\n")
        base = self.fixture.commit(self.fixture.candidate)
        self.fixture.profile["baselineCommit"] = base
        self.revision = self.fixture.review_context()["revision"]
        self.policy_path.write_bytes(canonical_json({**self.policy, "reviewRevision": self.revision}))
        self.evidence(preparation=True)
        report = self.report(prospective=True)
        self.assert_fresh(report, "prior_baseline_literal_not_passed")
        self.assert_prospective(report, "ready")
        self.assertEqual(report["cases"][0]["prior"]["baselineReplay"]["status"], "failed")

    def test_prospective_requires_matching_base_bytecode(self):
        def change_base(*args):
            simulate_worker(*args)
            bytecode = digest(b"different base bytecode")
            replace_proposal(args[-2], lambda proposal: proposal["base"].update(bytecodeDigest=bytecode),
                             change_replay=lambda replay: replay["base"].update(bytecodeDigest=bytecode))

        self.evidence(prior_runner=change_base, preparation=True)
        report = self.report(prospective=True)
        self.assert_fresh(report, "baseline_evidence_changed")
        self.assert_prospective(report, "ready")

    def test_current_preparation_fallback_retains_reasons_without_an_observation(self):
        self.evidence(preparation=True, absent_current=True)
        report = self.report(prospective=True)
        self.assert_fresh(report, "current_preparation_fallback")
        current = self.assert_prospective(report, "fallback")
        self.assertEqual(current["preparationReasons"], ["candidate:source_unavailable"])

    def test_current_preparation_unavailable_retains_originating_reason(self):
        def unavailable(*args):
            raise ReviewFailure("worker_execution_unavailable")

        self.evidence(preparation=True, current_runner=unavailable)
        report = self.report(prospective=True)
        self.assert_fresh(report, "current_preparation_unavailable")
        current = self.assert_prospective(report, "unavailable")
        self.assertEqual(current["preparationReason"], "worker_execution_unavailable")

    def test_paired_shadow_assessor_cannot_use_a_current_preparation_run(self):
        self.evidence(preparation=True)
        self.assert_fresh(self.report(), "current_run_metadata_mismatch")

    def test_prospective_assessor_cannot_use_a_current_replay_run(self):
        self.evidence()
        report = self.report(prospective=True)
        self.assert_fresh(report, "current_run_metadata_mismatch")
        self.assert_prospective(report, "unavailable")

    def test_prospective_checks_artifact_name_and_distinct_inventory(self):
        self.archive_changes[1] = lambda contents: contents.update({"replay.json": b"{}"})
        self.evidence(preparation=True)
        report = self.report(prospective=True)
        self.assert_fresh(report, "current_invalid_preparation_inventory")
        self.assert_prospective(report, "unavailable")
        artifact = self.api.metadata[f"repos/{REVIEWER}/actions/artifacts/{self.current.artifact_id}"]
        with patch.dict(artifact, {"name": "splash-closed-vm-shadow"}):
            self.assert_fresh(self.report(prospective=True), "current_artifact_metadata_mismatch")

    def test_prospective_checks_file_binding_and_dispatch_profile(self):
        def alter_dispatch(contents):
            envelope = json.loads(contents[PREPARATION_ENVELOPE])
            envelope["dispatch"]["workflowId"] += 1
            contents[PREPARATION_ENVELOPE] = canonical_json(envelope)

        self.archive_changes[1] = alter_dispatch
        self.evidence(preparation=True)
        report = self.report(prospective=True)
        self.assert_fresh(report, "current_preparation_envelope_mismatch")
        self.assert_prospective(report, "unavailable")

    def test_prospective_rejects_staged_receipt_byte_disagreement(self):
        self.archive_changes[1] = lambda files: files.update(
            {"preparation-receipt.json": files["preparation-receipt.json"] + b"\n"},
        )
        self.evidence(preparation=True)
        report = self.report(prospective=True)
        self.assert_fresh(report, "current_preparation_file_digest_mismatch")
        self.assert_prospective(report, "unavailable")

    def test_prospective_requires_equal_worker_source_archive(self):
        def change_worker_archive(contents):
            envelope = json.loads(contents[PREPARATION_ENVELOPE])
            envelope["inputs"]["worker"]["archiveDigest"] = digest(b"different worker source archive")
            contents[PREPARATION_ENVELOPE] = canonical_json(envelope)

        self.archive_changes[1] = change_worker_archive
        self.evidence(preparation=True)
        report = self.report(prospective=True)
        self.assert_fresh(report, "shadow_environment_mismatch")
        self.assert_prospective(report, "ready")

    def test_prospective_mandatory_stays_required_with_ready_preparation(self):
        self.fixture.profile["mandatory"] = True
        self.revision = self.fixture.review_context()["revision"]
        self.policy_path.write_bytes(canonical_json({**self.policy, "reviewRevision": self.revision}))
        self.evidence(preparation=True)
        report = self.report(prospective=True)
        self.assert_fresh(report, "mandatory_obligation")
        self.assert_prospective(report, "ready")

    def test_prospective_rechecks_artifact_metadata_after_read(self):
        self.evidence(preparation=True)
        download = self.api.download

        def change_metadata(route, destination, **kwargs):
            download(route, destination, **kwargs)
            if route.endswith(f"/{self.current.artifact_id}/zip"):
                artifact = self.api.metadata[route.removesuffix("/zip")]
                artifact["digest"] = digest(b"changed archive")

        with patch.object(self.api, "download", side_effect=change_metadata):
            self.assert_fresh(self.report(prospective=True), "current_artifact_metadata_changed")

    def test_prospective_rejects_same_second_dispatch_and_stale_ref(self):
        self.evidence(preparation=True)
        run = self.api.metadata[f"repos/{REVIEWER}/actions/runs/{self.current.run_id}"]
        with patch.dict(run, {"created_at": "2026-11-30T00:00:15Z"}):
            self.assert_fresh(self.report(prospective=True), "run_order_mismatch")
        with patch.object(self.api, "current", self.prior.candidate):
            self.assert_fresh(self.report(prospective=True), "candidate_commit_mismatch")


class BoundedDownloadTests(unittest.TestCase):
    def test_exact_download_and_oversized_response(self):
        provider = GitHub()
        command = [sys.executable, "-c", "import sys; sys.stdout.buffer.write(b'x' * 16)"]
        with TemporaryDirectory() as directory, patch.object(provider, "api_command", return_value=command):
            target = Path(directory)
            provider.download("test-route", target / "exact", limit=16)
            self.assertEqual((target / "exact").read_bytes(), b"x" * 16)
            with self.assertRaisesRegex(ReviewFailure, "artifact_archive_mismatch"):
                provider.download("test-route", target / "oversized", limit=15)
            self.assertLessEqual((target / "oversized").stat().st_size, 15)


if __name__ == "__main__":
    unittest.main()
