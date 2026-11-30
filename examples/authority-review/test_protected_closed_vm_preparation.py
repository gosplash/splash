"""Verify the protected local preparation receipt with committed fixtures."""

import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import Mock

import test_protected_closed_vm as shadow
import test_protected_closed_vm_applicability as applicability
from protected_review import ReviewFailure


RECEIPT = "preparation-receipt.json"
PREPARATION = "preparation.json"
FAULT = b"module verification_probe\nfn divide(n: Int) -> Int { return 42 / n }\nfn main() { println(divide(0)) }\n"
IMPORT = b"module verification_probe\nuse std/inventory as stock\nfn main() { println(42) }\n"


def simulate_preparation(executable, expected, image, base, candidate, output, mandatory):
    with tempfile.TemporaryDirectory() as directory:
        controls = Path(directory) / "shadow"
        shadow.simulate_worker(executable, expected, image, base, candidate, controls, mandatory)
        record = json.loads((controls / "proposal.json").read_bytes())
    del record["decision"]
    reasons = []
    for side, path in (("base", base), ("candidate", candidate)):
        prepared = record[side]
        prepared["limits"] = json.loads((path / "limits.json").read_bytes())
        if prepared["admission"] == "unavailable":
            reasons.append(f"{side}:{prepared['reason']}")
        if prepared["limits"] != shadow.LIMITS:
            reasons.append(f"{side}:limits_outside_closed_profile")
    record.update(mode="prepare_only", status="fallback" if reasons else "prepared", reasons=reasons)
    output.mkdir()
    shadow.write_json(output / PREPARATION, record)


class ProtectedPreparationTests(unittest.TestCase):
    def setUp(self):
        from protected_closed_vm import run_preparation

        self.run_preparation = run_preparation
        self.new_fixture()

    def new_fixture(self):
        self.fixture = shadow.ClosedVMFixture()
        self.fixture.setUp()
        self.addCleanup(self.fixture.doCleanups)
        self.output = self.fixture.root / "prepared"

    def provision(self, *, real=False):
        return self.fixture.invoke(real=real)

    def prepare(self, *, runner=simulate_preparation, candidate=None):
        args = list(self.fixture.run_args)
        args[-1] = self.output
        if candidate is not None:
            args[4] = candidate
        report = self.run_preparation(*args, run={"id": 31, "attempt": 1},
                                      **({} if runner is None else {"runner": runner}))
        self.assertEqual(json.loads((self.output / RECEIPT).read_bytes()), report)
        self.assertEqual(report["mode"], "prepare_only")
        self.assertIs(report["fullReplayRequired"], True)
        self.assertTrue({"decision", "confirmedUnaffected", "replayOutcomes", "ledgers"}.isdisjoint(report))
        return report

    def assert_matched(self, receipt, status):
        self.assertEqual(set(path.name for path in self.output.iterdir()), {RECEIPT, PREPARATION})
        self.assertEqual((receipt["status"], receipt["evidenceStatus"]), (status, "matched"))
        data = (self.output / PREPARATION).read_bytes()
        self.assertEqual(receipt["workerPreparationDigest"], shadow.digest(data))
        worker = json.loads(data)
        self.assertTrue({"decision", "confirmedUnaffected", "replayOutcomes", "ledgers"}.isdisjoint(worker))
        return worker

    def assert_unavailable(self, receipt, reason):
        self.assertEqual(set(path.name for path in self.output.iterdir()), {RECEIPT})
        self.assertEqual((receipt["status"], receipt["evidenceStatus"]), ("unavailable", "unavailable"))
        self.assertEqual(receipt["reason"], reason)
        self.assertNotIn("workerPreparationDigest", receipt)

    def test_ready_receipt_binds_same_git_worker_and_snapshots_as_shadow(self):
        replayed = self.provision()
        report = self.prepare()
        prepared = self.assert_matched(report, "ready")
        for field in ("review", "candidateRepository", "candidateRef", "snapshots", "worker",
                      "oracleDigest", "limitsDigest", "limits", "mandatory", "fullReplayRequired", "additionalSuites"):
            self.assertEqual(report[field], replayed[field])
        proposal = json.loads((self.fixture.output / "proposal.json").read_bytes())
        self.assertEqual(prepared["base"], proposal["base"])
        self.assertEqual(prepared["candidate"], proposal["candidate"])

    def test_hosted_observation_assessor_rejects_the_protected_preparation_bundle(self):
        self.provision()
        self.assert_matched(self.prepare(), "ready")

        assessor = applicability.ApplicabilityTests()
        assessor.setUp()
        self.addCleanup(assessor.doCleanups)

        def replace_observation(contents):
            contents.clear()
            contents.update({path.name: path.read_bytes() for path in self.output.iterdir()})

        assessor.archive_changes[0] = replace_observation
        assessor.evidence()
        report = assessor.report()
        self.assertEqual(report["status"], "fresh_replay_required")
        self.assertEqual(report["reason"], "prior_invalid_shadow_inventory")
        self.assertEqual(report["cases"][0]["current"]["replayStatus"], "passed")

    def test_missing_source_has_verified_fallback(self):
        self.fixture.candidate_source.unlink()
        self.provision()
        report = self.prepare()
        prepared = self.assert_matched(report, "fallback")
        self.assertEqual(report["reasons"], ["candidate:source_unavailable"])
        self.assertEqual((prepared["base"]["admission"], prepared["candidate"]["admission"]),
                         ("admitted", "unavailable"))

    def test_narrowed_limits_have_verified_fallback(self):
        self.fixture.profile["limits"] = {**shadow.LIMITS, "outputBytes": 1}
        self.provision()
        report = self.prepare()
        self.assert_matched(report, "fallback")
        self.assertEqual(report["reasons"], ["base:limits_outside_closed_profile",
                                            "candidate:limits_outside_closed_profile"])

    def test_worker_self_measurement_unavailable_or_changed_remains_fallback(self):
        self.provision()
        for reason in ("executable_measurement_unavailable", "executable_measurement_changed"):
            with self.subTest(reason=reason):
                self.output = self.fixture.root / reason

                def runner(*args):
                    simulate_preparation(*args)
                    report = args[-2] / PREPARATION
                    data = json.loads(report.read_bytes())
                    if reason == "executable_measurement_unavailable":
                        for name in ("harnessDigest", "compilerDigest", "runtimeDigest"):
                            del data["measurement"][name]
                    shadow.write_json(report, {**data, "status": "fallback", "reasons": [reason]})

                receipt = self.prepare(runner=runner)
                self.assert_matched(receipt, "fallback")
                self.assertEqual(receipt["reasons"], [reason])

    def test_wrong_executable_bytes_are_reported_before_launch(self):
        self.fixture.profile["workerDigest"] = shadow.digest(b"expected other worker")
        self.provision()
        runner = Mock(side_effect=AssertionError("launch on pin mismatch"))
        report = self.prepare(runner=runner)
        runner.assert_not_called()
        self.assert_unavailable(report, "worker_digest_mismatch")
        self.assertFalse(report["worker"]["launchAttempted"])
        self.assertEqual(report["worker"]["measuredDigest"], shadow.digest(self.fixture.worker.read_bytes()))

    def test_wrong_candidate_pin_is_rejected_before_launch(self):
        self.provision()
        runner = Mock(side_effect=AssertionError("launch on candidate mismatch"))
        with self.assertRaisesRegex(ReviewFailure, "^candidate_commit_mismatch$"):
            self.prepare(runner=runner, candidate=self.fixture.baseline)
        runner.assert_not_called()
        self.assertFalse(self.output.exists())

    def test_extra_worker_evidence_or_contradictory_report_is_unavailable(self):
        self.provision()
        for name, change in (
            ("replay ledger", lambda path, data: (path / "replay.json").write_bytes(b"{}")),
            ("false fallback", lambda path, data: data.update(status="fallback", reasons=["candidate:source_unavailable"])),
            ("wrong capture", lambda path, data: data["candidate"].update(snapshotDigest=shadow.digest(b"other"))),
            ("wrong analysis", lambda path, data: data["candidate"]["identity"].update(analysisId="unknown")),
            ("wrong executable", lambda path, data: data["measurement"].update(compilerDigest=shadow.digest(b"other"))),
            ("execution assertion", lambda path, data: data.update(confirmedUnaffected=True)),
            ("nested execution assertion", lambda path, data: data["candidate"].update(output="42\n")),
            ("untyped diagnostic", lambda path, data: data["candidate"].update(diagnostics=["fixture diagnostic"])),
            ("missing diagnostic fields", lambda path, data: data["candidate"].update(diagnostics=[{"code": "TYPE_ERROR"}])),
        ):
            with self.subTest(name=name):
                self.output = self.fixture.root / name

                def runner(*args):
                    simulate_preparation(*args)
                    path = args[-2]
                    data = json.loads((path / PREPARATION).read_bytes())
                    change(path, data)
                    shadow.write_json(path / PREPARATION, data)

                self.assert_unavailable(self.prepare(runner=runner), "invalid_worker_preparation")

    def test_unavailable_source_cannot_be_represented_as_ready(self):
        self.fixture.candidate_source.unlink()
        self.provision()

        def runner(*args):
            simulate_preparation(*args)
            report = args[-2] / PREPARATION
            data = json.loads(report.read_bytes())
            shadow.write_json(report, {**data, "status": "prepared", "reasons": []})

        self.assert_unavailable(self.prepare(runner=runner), "invalid_worker_preparation")

    def test_missing_source_requires_unanalyzed_snapshot(self):
        self.fixture.candidate_source.unlink()
        self.provision()
        for field, value in (
            ("sourceVerification", "verified"),
            ("effectComplete", True),
            ("root", {"path": "main.splash", "module": "verification_probe", "name": "main"}),
            ("diagnostics", [{"code": "TYPE_ERROR", "phase": "type", "severity": "error", "message": "fixture"}]),
            ("hostImports", 1),
        ):
            with self.subTest(field=field):
                self.output = self.fixture.root / field

                def runner(*args):
                    simulate_preparation(*args)
                    report = args[-2] / PREPARATION
                    data = json.loads(report.read_bytes())
                    data["candidate"][field] = value
                    shadow.write_json(report, data)

                self.assert_unavailable(self.prepare(runner=runner), "invalid_worker_preparation")

    def test_copied_executable_must_still_match_before_publication(self):
        self.provision()

        def runner(*args):
            simulate_preparation(*args)
            executable = args[0]
            executable.chmod(0o700)
            executable.write_bytes(b"worker changed while preparation ran")

        self.assert_unavailable(self.prepare(runner=runner), "worker_digest_changed")

    def test_actual_worker_matches_separately_executed_shadow(self):
        for name, source, limits, prepared_status, replay_status, reason in (
            ("literal", shadow.SOURCE, shadow.LIMITS, "ready", "passed", None),
            ("fault", FAULT, shadow.LIMITS, "ready", "failed", None),
            ("missing", None, shadow.LIMITS, "fallback", "not_run", "candidate:source_unavailable"),
            ("import", IMPORT, shadow.LIMITS, "fallback", "not_run", "candidate:source_imports_outside_closed_scope"),
            ("diagnostic", b"module verification_probe\nfn main() { println( }\n", shadow.LIMITS,
             "fallback", "not_run", "candidate:source_analysis_failed"),
            ("tight", shadow.SOURCE, {**shadow.LIMITS, "outputBytes": 1}, "fallback", "failed",
             "candidate:limits_outside_closed_profile"),
        ):
            with self.subTest(name=name):
                self.new_fixture()
                self.fixture.use_real_worker()
                self.fixture.profile["limits"] = limits
                if source is None:
                    self.fixture.candidate_source.unlink()
                else:
                    self.fixture.candidate_source.write_bytes(source)
                replayed = self.provision(real=True)
                report = self.prepare(runner=None)
                prepared = self.assert_matched(report, prepared_status)
                proposal = json.loads((self.fixture.output / "proposal.json").read_bytes())
                self.assertEqual(prepared["base"], proposal["base"])
                self.assertEqual(prepared["candidate"], proposal["candidate"])
                self.assertEqual(replayed["replayOutcomes"]["candidate"]["status"], replay_status)
                if reason is not None:
                    self.assertIn(reason, report["reasons"])
                if name == "diagnostic":
                    diagnostics = prepared["candidate"]["diagnostics"]
                    self.assertTrue(diagnostics)
                    self.assertTrue(all(isinstance(item["code"], str) for item in diagnostics))


if __name__ == "__main__":
    unittest.main()
