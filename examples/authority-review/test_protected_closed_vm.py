"""Exercise pinned Git staging and the independent closed-VM evidence receipt."""

import base64
import hashlib
import json
import os
from pathlib import Path
import stat
import subprocess
import tempfile
import unittest
from unittest.mock import patch

from protected_closed_vm import run_shadow
from protected_review import ReviewFailure


IMAGE = os.environ.get("SPLASH_TEST_ORACLE_IMAGE") or (
    "python@sha256:f0fa218d5b06f9b9235024fa061cde2cb141f726de52134471053d2d9b5324a3"
)
LIMITS = {"instructions": 100, "frames": 4, "aggregateSlots": 16, "outputBytes": 32}
SOURCE = b"module verification_probe\nfn main() { println(6 * 7) }\n"
ORACLE = b"42\n"
SOURCE_PATH = "probe/entry.splash"
REF = "refs/heads/integration"
REAL_WORKER = os.environ.get("SPLASH_TEST_CLOSED_VM_WORKER")


def digest(data):
    return "sha256:" + hashlib.sha256(data).hexdigest()


def write_json(path, value):
    return path.write_text(json.dumps(value) + "\n", encoding="utf-8")


def replace_proposal(directory, change, *, change_replay=None):
    frozen = directory / "proposal.json"
    proposal = json.loads(frozen.read_bytes())
    change(proposal)
    write_json(frozen, proposal)
    replay_path = directory / "replay.json"
    replay = json.loads(replay_path.read_bytes())
    replay["proposalDigest"] = digest(frozen.read_bytes())
    if change_replay is not None:
        change_replay(replay)
    write_json(replay_path, replay)


def simulated_identity(source, version):
    def field(text):
        # All fields in these fixtures fit the one-byte form of the varint.
        encoded = text.encode("ascii")
        return bytes([len(encoded)]) + encoded

    source_prefix = "splash-source-v1:sha256:"
    analysis_prefix = "splash-analysis-v1:sha256:"
    source_manifest = field(source_prefix) + field("main.splash") + hashlib.sha256(source).digest()
    source_id = source_prefix + hashlib.sha256(source_manifest).hexdigest()
    analysis_manifest = b"".join(map(field, (analysis_prefix, source_id, "main.splash", version)))
    return {"sourceId": source_id, "analysisId": analysis_prefix + hashlib.sha256(analysis_manifest).hexdigest()}


def simulate_worker(executable, expected, image, base, candidate, output, mandatory, *, version="9"):
    measurement = dict(
        harnessDigest=expected, compilerDigest=expected, runtimeDigest=expected,
        goVersion="go1.26.3", goos="linux", goarch="amd64",
        environmentDigest=digest(b"closed-vm-platform-v1\ngo1.26.3\nlinux\namd64"),
    )
    proposal = dict(
        schemaVersion=1, mode="shadow", caseId="closed-vm.literal-total",
        measurement=measurement, expectedExecutableDigest=expected,
        mandatory=mandatory, oracleDigest=digest(ORACLE), requiresReplay=True,
    )
    replay = dict(schemaVersion=1, caseId=proposal["caseId"], proposalMatched=True, measurementMatched=True)
    for side, stage in [("base", base), ("candidate", candidate)]:
        inputs = {}
        for key, name, role in [
            ("source", "main.splash", "compiler_source"),
            ("oracle", "oracle.txt", "declared_oracle"),
            ("limits", "limits.json", "execution_limits"),
            ("outsideScope", "unrelated.splash", "outside_scope_context"),
        ]:
            inputs[key] = dict(path=name, role=role, status="missing")
            if (stage / name).exists():
                inputs[key].update(status="captured", digest=digest((stage / name).read_bytes()))
        source_path = stage / "main.splash"
        identity = simulated_identity(source_path.read_bytes(), version) if source_path.is_file() else None
        snapshot = "".join(
            f"{item['path']}\n{item['status']}\n{item.get('digest', '')}\n" for item in inputs.values()
        )
        proposal[side] = dict(
            inputs=inputs, limits=LIMITS, snapshotDigest=digest(snapshot.encode()),
            sourceVerification="verified" if identity else "unavailable", effectComplete=bool(identity),
            hostImports=0, toolExports=0, approvalGates=0, approvalCapture=False, diagnostics=[],
            root=dict(path="main.splash", module="verification_probe", name="main") if identity else None,
            identity=identity,
            admission="admitted" if identity else "unavailable",
        )
        if identity:
            bytecode = digest(source_path.read_bytes())
            proposal[side]["bytecodeDigest"] = bytecode
            actual = b"41\n" if b"println(41)" in source_path.read_bytes() else ORACLE
            replay[side] = dict(
                status="passed" if actual == ORACLE else "failed",
                output=actual.decode(), outputBase64=base64.b64encode(actual).decode(),
                outputDigest=digest(actual), bytecodeDigest=bytecode,
            )
            if actual != ORACLE:
                replay[side]["reason"] = "literal_oracle_mismatch"
        else:
            proposal[side]["reason"] = "source_unavailable"
            replay[side] = dict(status="not_run", reason="source_unavailable", output="", outputBase64=None)
    left, right = proposal["base"], proposal["candidate"]
    if right["admission"] == "unavailable":
        decision, reason = "fallback", "candidate:source_unavailable"
    elif left["identity"] != right["identity"]:
        decision, reason = "required", "source_bytes_changed"
    elif mandatory:
        decision, reason = "required", "mandatory_obligation"
    else:
        decision, reason = "unaffected", "identical_closed_inputs"
    proposal.update(decision=decision, reasons=[reason])
    replay["confirmedUnaffected"] = decision == "unaffected"
    output.mkdir()
    frozen = output / "proposal.json"
    write_json(frozen, proposal)
    replay["proposalDigest"] = digest(frozen.read_bytes())
    write_json(output / "replay.json", replay)


class ClosedVMFixture(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory(prefix="splash-protected-shadow-tests-")
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.candidate_checkout = self.root / "candidate"
        self.review_checkout = self.root / "review"
        for checkout in (self.candidate_checkout, self.review_checkout):
            checkout.mkdir()
            self.git(checkout, "init", "--quiet")
        self.candidate_source = self.candidate_checkout / SOURCE_PATH
        self.candidate_source.parent.mkdir()
        self.candidate_source.write_bytes(SOURCE)
        (self.candidate_checkout / "other.splash").write_text("first outside version\n")
        self.baseline = self.commit(self.candidate_checkout)
        self.worker = self.root / "worker"
        self.worker.write_bytes(b"test worker payload")
        self.output = self.root / "report"
        self.profile = dict(
            schemaVersion=1, candidateRepository="https://github.com/example/source",
            candidateRef=REF, baselineCommit=self.baseline, sourcePath=SOURCE_PATH,
            workerRevision="a" * 40, workerDigest=digest(self.worker.read_bytes()), analysisRulesVersion="9",
            workerImage=IMAGE, oracle=ORACLE.decode(), limits=LIMITS, mandatory=False,
        )

    def git(self, checkout, *args):
        return subprocess.check_output([
            "git", "-C", checkout, "-c", "user.name=Test", "-c",
            "user.email=test@example.test", *args,
        ], stderr=subprocess.PIPE, text=True).strip()

    def commit(self, checkout):
        self.git(checkout, "add", "--all")
        self.git(checkout, "commit", "--quiet", "--allow-empty", "-m", "fixture")
        return self.git(checkout, "rev-parse", "HEAD")

    def invoke(self, *, expected=None, runner=simulate_worker, real=False, mutate_objects=None):
        profile_path = self.review_checkout / "closed-vm-shadow.json"
        write_json(profile_path, self.profile)
        revision = self.commit(self.review_checkout)
        profile_digest = digest(profile_path.read_bytes())
        # Prove the runner sees the pinned protected object, independently of the live file.
        profile_path.write_bytes(b"working tree has a different profile")
        candidate = self.commit(self.candidate_checkout)
        self.git(self.candidate_checkout, "update-ref", REF, candidate)
        bare = self.root / "candidate.git"
        self.git(self.root, "clone", "--quiet", "--bare", self.candidate_checkout, bare)
        if mutate_objects is not None:
            mutate_objects(bare, candidate)
        self.run_args = (
            self.review_checkout / ".git", revision, "example/review", bare,
            expected or candidate, self.worker, self.output,
        )
        run_shadow(
            *self.run_args, run={"id": 31, "attempt": 1},
            **({} if real else {"runner": runner}),
        )
        report = json.loads((self.output / "shadow-receipt.json").read_bytes())
        self.assertEqual(report["review"]["profileDigest"], profile_digest)
        self.assertEqual(report["review"]["revision"], revision)
        self.assertEqual(report["review"]["run"], {"id": 31, "attempt": 1})
        self.assertEqual(report["snapshots"]["base"]["commit"], self.baseline)
        self.assertEqual(report["snapshots"]["candidate"]["commit"], candidate)
        self.assertEqual(report["snapshots"]["candidate"]["tree"],
                         self.git(self.candidate_checkout, "rev-parse", candidate + "^{tree}"))
        self.assertTrue(report["fullReplayRequired"])
        return report

    def assert_evidence(self, report, decision, candidate_status):
        self.assertEqual(report["decision"], decision)
        self.assertEqual(report["evidenceStatus"], "matched")
        self.assertEqual(report["replayOutcomes"]["base"]["status"], "passed")
        self.assertEqual(report["replayOutcomes"]["candidate"]["status"], candidate_status)
        for name in ("proposal.json", "replay.json"):
            self.assertEqual(report["ledgers"][name], digest((self.output / name).read_bytes()))

    def test_outside_change_replays_both_sides_and_binds_original_bytes(self):
        (self.candidate_checkout / "other.splash").write_text("changed outside")
        (self.candidate_checkout / "oracle.txt").write_bytes(b"41\n")
        report = self.invoke()
        self.assert_evidence(report, "unaffected", "passed")
        self.assertTrue(report["confirmedUnaffected"])
        left, right = report["snapshots"]["base"], report["snapshots"]["candidate"]
        self.assertNotEqual(left["tree"], right["tree"])
        self.assertEqual(left["source"], right["source"])
        self.assertEqual(right["source"]["digest"], digest(SOURCE))

    def test_in_scope_byte_change_requires_replay(self):
        self.candidate_source.write_bytes(SOURCE + b"fn dormant() {}\n")
        report = self.invoke()
        self.assert_evidence(report, "required", "passed")

    def test_actual_result_mismatch_is_retained(self):
        self.candidate_source.write_bytes(SOURCE.replace(b"6 * 7", b"41"))
        report = self.invoke()
        self.assert_evidence(report, "required", "failed")
        self.assertEqual(report["replayOutcomes"]["candidate"]["literalGrade"], "mismatch")

    def test_nonregular_git_path_is_unavailable_without_following_it(self):
        self.candidate_source.unlink()
        (self.candidate_source.parent / "target.splash").write_bytes(SOURCE)
        self.candidate_source.symlink_to("target.splash")
        report = self.invoke()
        self.assert_evidence(report, "fallback", "not_run")
        self.assertEqual(report["snapshots"]["candidate"]["source"]["status"], "nonregular")

    def test_missing_git_source_still_replays_baseline(self):
        self.candidate_source.unlink()
        report = self.invoke()
        self.assert_evidence(report, "fallback", "not_run")
        self.assertEqual(report["snapshots"]["candidate"]["source"]["status"], "missing")

    def test_missing_selected_git_blob_is_unavailable_and_still_replays_baseline(self):
        self.candidate_source.write_bytes(SOURCE + b"fn dormant() {}\n")

        def remove_blob(bare, candidate):
            object_id = self.git(bare, "rev-parse", candidate + ":" + SOURCE_PATH)
            # The local promisor still has this blob. Protected capture must not retrieve it.
            self.git(bare, "config", "remote.origin.promisor", "true")
            (bare / "objects" / object_id[:2] / object_id[2:]).unlink()

        report = self.invoke(mutate_objects=remove_blob)
        self.assert_evidence(report, "fallback", "not_run")
        capture = report["snapshots"]["candidate"]["source"]
        self.assertEqual(capture["status"], "unavailable")
        self.assertEqual(capture["mode"], "100644")
        self.assertNotIn("digest", capture)

    def test_large_blob_is_not_staged(self):
        self.candidate_source.write_bytes(b"x" * (65536 + 1))
        report = self.invoke()
        self.assert_evidence(report, "fallback", "not_run")
        self.assertEqual(report["snapshots"]["candidate"]["source"]["status"], "oversized")

    def test_wrong_worker_never_launches(self):
        self.worker.write_bytes(b"unexpected worker")
        report = self.invoke(runner=lambda *args: self.fail("unverified worker launched"))
        self.assertEqual(report["decision"], "fallback")
        self.assertEqual(report["reason"], "worker_digest_mismatch")
        self.assertFalse(report["worker"]["launchAttempted"])
        self.assertEqual(report["replayOutcomes"]["candidate"]["status"], "not_run")
        self.assertEqual({path.name for path in self.output.iterdir()}, {"shadow-receipt.json"})

    def test_wrong_registered_candidate_never_launches(self):
        with self.assertRaisesRegex(ReviewFailure, "candidate_commit_mismatch"):
            self.invoke(expected="f" * 40, runner=lambda *args: self.fail("wrong candidate"))
        self.assertFalse(self.output.exists())

    def test_mandatory_requires_fresh_replay(self):
        self.profile["mandatory"] = True
        self.assert_evidence(self.invoke(), "required", "passed")

    def test_invalid_joined_ledger_cannot_confirm_unaffected(self):
        def replace_ledger(*args):
            simulate_worker(*args)
            path = args[5] / "replay.json"
            replay = json.loads(path.read_bytes())
            replay["candidate"].update(outputBase64="??")
            write_json(path, replay)

        report = self.invoke(runner=replace_ledger)
        self.assertEqual(report["decision"], "fallback")
        self.assertEqual(report["evidenceStatus"], "unavailable")
        self.assertFalse(report["confirmedUnaffected"])
        self.assertEqual(report["reason"], "invalid_worker_evidence")
        self.assertEqual({path.name for path in self.output.iterdir()}, {"shadow-receipt.json"})

    def test_claimed_proposal_reasons_must_match_staged_evidence(self):
        def replace_reason(*args):
            simulate_worker(*args)
            replace_proposal(args[5], lambda proposal: proposal.update(reasons=["source_bytes_changed"]))

        report = self.invoke(runner=replace_reason)
        self.assertEqual(report["decision"], "fallback")
        self.assertEqual(report["reason"], "invalid_worker_evidence")

    def test_valid_format_but_wrong_source_or_analysis_identity_is_unavailable(self):
        def change_identity(proposal, key):
            for side in ("base", "candidate"):
                identity = proposal[side]["identity"]
                original = identity[key]
                identity[key] = original[:-1] + ("a" if original[-1] != "a" else "b")

        def wrong_identity_reports(*args, key):
            simulate_worker(*args)
            replace_proposal(args[5], lambda proposal: change_identity(proposal, key))

        for identity_key in ("sourceId", "analysisId"):
            with self.subTest(identity_key=identity_key):
                supplied = self.invoke if identity_key == "sourceId" else lambda **kwargs: run_shadow(
                    *self.run_args[:-1], self.root / "second-report", **kwargs,
                )
                report = supplied(runner=lambda *args: wrong_identity_reports(*args, key=identity_key))
                self.assertEqual(report["decision"], "fallback")
                self.assertEqual(report["reason"], "invalid_worker_evidence")

    def test_profile_binds_the_authorized_analysis_rules_version(self):
        self.profile["analysisRulesVersion"] = "10"
        report = self.invoke(runner=lambda *args: simulate_worker(*args, version="10"))
        self.assert_evidence(report, "unaffected", "passed")
        self.assertEqual(report["worker"]["analysisRulesVersion"], "10")

    def test_missing_source_must_have_an_explicit_unavailability_reason(self):
        self.candidate_source.unlink()

        def change_reason(proposal):
            proposal["candidate"]["reason"] = "outside_vm_subset"
            proposal["reasons"] = ["candidate:outside_vm_subset"]

        def replace_reason(*args):
            simulate_worker(*args)
            replace_proposal(args[5], change_reason,
                             change_replay=lambda replay: replay["candidate"].update(reason="outside_vm_subset"))

        report = self.invoke(runner=replace_reason)
        self.assertEqual(report["decision"], "fallback")
        self.assertEqual(report["reason"], "invalid_worker_evidence")

    def test_failed_publication_leaves_no_visible_bundle_and_can_retry(self):
        original = Path.write_bytes

        def fail_receipt(path, data):
            if path.name == "shadow-receipt.json":
                raise OSError("synthetic write failure")
            return original(path, data)

        with patch.object(Path, "write_bytes", fail_receipt):
            with self.assertRaisesRegex(OSError, "synthetic write failure"):
                self.invoke()
        self.assertFalse(self.output.exists())
        report = run_shadow(*self.run_args, runner=simulate_worker)
        self.assert_evidence(report, "unaffected", "passed")

    def test_staged_container_input_readability_is_independent_of_umask(self):
        def check_modes(*args):
            for fixture in args[3:5]:
                self.assertEqual(stat.S_IMODE(fixture.parent.stat().st_mode), 0o700)
                self.assertEqual(stat.S_IMODE(fixture.stat().st_mode), 0o755)
                for path in fixture.iterdir():
                    self.assertEqual(stat.S_IMODE(path.stat().st_mode), 0o444)
            simulate_worker(*args)

        old_mask = os.umask(0o077)
        try:
            report = self.invoke(runner=check_modes)
        finally:
            os.umask(old_mask)
        self.assert_evidence(report, "unaffected", "passed")

    def test_executable_failure_records_unavailable_evidence(self):
        def unavailable(*args):
            raise ReviewFailure("worker_execution_unavailable")

        report = self.invoke(runner=unavailable)
        self.assertEqual(report["decision"], "fallback")
        self.assertEqual(report["evidenceStatus"], "unavailable")
        self.assertTrue(report["worker"]["launchAttempted"])
        self.assertEqual(report["replayOutcomes"]["base"]["status"], "unavailable")
        self.assertEqual({path.name for path in self.output.iterdir()}, {"shadow-receipt.json"})

    def use_real_worker(self):
        if not REAL_WORKER:
            self.skipTest("set SPLASH_TEST_CLOSED_VM_WORKER to a Linux amd64 build")
        self.worker = Path(REAL_WORKER)
        self.profile["workerDigest"] = digest(self.worker.read_bytes())
        self.profile["workerRevision"] = os.environ.get("SPLASH_TEST_CLOSED_VM_WORKER_REVISION", "a" * 40)

    def test_real_container_joins_ledgers_and_literal(self):
        self.use_real_worker()
        self.candidate_source.write_bytes(SOURCE.replace(b"6 * 7", b"41"))
        report = self.invoke(real=True)
        self.assert_evidence(report, "required", "failed")
        self.assertEqual(report["replayOutcomes"]["candidate"]["literalGrade"], "mismatch")

    def test_real_container_replays_both_sides_for_unaffected(self):
        self.use_real_worker()
        (self.candidate_checkout / "other.splash").write_text("changed outside")
        report = self.invoke(real=True)
        self.assert_evidence(report, "unaffected", "passed")
        self.assertTrue(report["confirmedUnaffected"])

    def test_real_container_replays_admitted_side_when_source_unavailable(self):
        self.use_real_worker()
        self.candidate_source.unlink()
        report = self.invoke(real=True)
        self.assert_evidence(report, "fallback", "not_run")

    def test_real_container_records_failure_under_tighter_output_bound(self):
        self.use_real_worker()
        self.profile["limits"] = {**LIMITS, "outputBytes": 1}
        report = self.invoke(real=True)
        self.assertEqual(report["decision"], "fallback")
        self.assertEqual(report["evidenceStatus"], "matched")
        self.assertEqual(report["replayOutcomes"]["candidate"]["reason"], "output_limit")
