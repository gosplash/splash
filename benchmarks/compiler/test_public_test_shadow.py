"""Acceptance tests for the public shadow proposal and scoring."""

from copy import deepcopy
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

import public_shadow_experiment as experiment
import public_test_shadow as shadow

from public_test_attribution import INVOICE_GRADER, INVOICE_REFERENCE, ROOT, build_report
from public_shadow_experiment import NATIVE_MONITOR, SURVIVOR_PROBE, classify, expected_matches, measurements, replay_lane
from public_test_shadow import propose

INVOICE_IDS = ["invoice.splash-vm.reference", "invoice.splash-go.reference"]
WAREHOUSE = "warehouse.vm2.oracle"
GOVERNED = "warehouse.governed.oracle"
TEST_IDS = INVOICE_IDS + [WAREHOUSE, GOVERNED]


class PublicTestShadowTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        scratch = tempfile.TemporaryDirectory()
        cls.addClassCleanup(scratch.cleanup)
        cls.compiler = Path(scratch.name) / "splash"
        subprocess.run(
            ["go", "build", "-o", str(cls.compiler), "./cmd/splash"],
            cwd=ROOT, check=True, timeout=120,
        )
        cls.baseline = build_report(ROOT, cls.compiler)

    def setUp(self):
        scratch = tempfile.TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        self.candidate = Path(scratch.name)
        for path in {item["path"] for test in self.baseline["tests"] for item in test["inputs"]}:
            target = self.candidate / path
            target.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(ROOT / path, target)

    def edit(self, path, find, replacement):
        source = self.candidate / path
        original = source.read_text()
        self.assertEqual(original.count(find), 1)
        source.write_text(original.replace(find, replacement))

    def proposal(self, changed_paths, **options):
        return propose(ROOT, self.candidate, self.compiler, changed_paths, baseline=self.baseline, **options)

    def test_body_edit_selects_invoice_roots_and_keeps_full_suite(self):
        self.edit(INVOICE_REFERENCE, "+ 50", "+ 49")
        report = self.proposal([INVOICE_REFERENCE])
        self.assertEqual(report["rawSelected"], INVOICE_IDS)
        self.assertEqual(report["effectiveSuite"], TEST_IDS)
        self.assertTrue(report["fallback"]["required"])
        for result in report["tests"][:2]:
            reason, = result["reasons"]
            self.assertEqual(reason["kind"], "checked_root_affected")
            self.assertEqual(reason["root"], {
                "path": "probe.splash", "module": "invoice_probe", "name": "main", "kind": "function",
            })
            self.assertEqual(reason["captures"], ["base", "candidate"])
            self.assertEqual(reason["witnesses"], [
                {"capture": "base", "kind": "call_dependency"},
                {"capture": "candidate", "kind": "call_dependency"},
            ])

    def test_scope_only_widening_is_not_a_checked_dependency(self):
        source = self.candidate / INVOICE_REFERENCE
        source.write_bytes(source.read_bytes() + b"\n// Comment after the declarations\n")
        for mode in ("exact", "projection"):
            with self.subTest(root_evidence=mode):
                report = self.proposal([INVOICE_REFERENCE], root_evidence=mode)
                self.assertEqual(report["rawSelected"], [])
                self.assertIn("impact_coverage_incomplete", report["fallback"]["causes"])
                self.assertIn("impact_root_only_coverage_widening", report["fallback"]["causes"])
                self.assertEqual(report["effectiveSuite"], TEST_IDS)

    def test_actual_warehouse_analysis_failure_matches_the_rejected_capture(self):
        entry = "examples/warehouse-vm2/main.splash"
        (self.candidate / entry).write_text('module warehouse\nfn main() { let units: Int = "invalid" }\n')
        proposal = self.proposal([entry])
        recipe = next(test for test in self.baseline["tests"] if test["testId"] == WAREHOUSE)
        with tempfile.TemporaryDirectory() as logs:
            result, diagnostic = replay_lane(
                recipe, self.candidate, {"python3": sys.executable, "{splash}": str(self.compiler)},
                os.environ, Path(logs), "type-error", proposal["tests"][2]["captures"],
            )
        self.assertIn("source analysis: type errors", diagnostic)
        self.assertEqual(result["classification"], "source_rejected")

    def test_unattributed_file_has_no_raw_proposal_and_preserves_fallback(self):
        outside = "benchmarks/ttcs/invoice/oracle/testdata/go/invoice.go"
        report = self.proposal([outside])
        self.assertEqual(report["rawSelected"], [])
        self.assertEqual(report["effectiveSuite"], TEST_IDS)
        self.assertEqual(report["outsideAttributedPaths"], [outside])
        self.assertIn("changed_paths_outside_attribution", report["fallback"]["causes"])

    def test_fixture_bytes_propose_the_test_without_source_impact(self):
        fixture = "examples/warehouse-vm2/fixture.json"
        self.edit(fixture, "[41, 4, 5]", "[41, 5, 5]")
        report = self.proposal([fixture])
        self.assertEqual(report["rawSelected"], [WAREHOUSE])
        test = report["tests"][2]
        reason, = test["reasons"]
        self.assertEqual(reason["kind"], "declared_input_changed")
        self.assertEqual(reason["path"], fixture)
        self.assertNotEqual(reason["baseDigest"], reason["candidateDigest"])
        self.assertEqual(test["captures"][0]["status"], "unchanged")

    def test_truncated_impact_preserves_exact_invoice_roots_and_full_fallback(self):
        self.edit(INVOICE_REFERENCE, "+ 50", "+ 49")
        report = self.proposal([INVOICE_REFERENCE], limit=1)
        self.assertEqual(report["rawSelected"], INVOICE_IDS)
        self.assertIn("impact_projection_truncated", report["fallback"]["causes"])
        self.assertEqual(report["effectiveSuite"], TEST_IDS)
        for test in report["tests"][:2]:
            root = test["captures"][0]["exactRoot"]
            self.assertTrue(root["base"]["complete"])
            self.assertTrue(root["candidate"]["complete"])

    def test_projection_mode_preserves_the_captured_legacy_cutoff(self):
        self.edit(INVOICE_REFERENCE, "+ 50", "+ 49")
        full = self.proposal([INVOICE_REFERENCE], root_evidence="projection")
        self.assertEqual(full["rootEvidence"], "projection")
        self.assertEqual(full["rawSelected"], INVOICE_IDS)
        self.assertEqual(full["tests"][0]["reasons"][0]["captures"], ["base", "candidate"])
        self.assertNotIn("exactRoot", full["tests"][0]["captures"][0])

        limited = self.proposal([INVOICE_REFERENCE], limit=1, root_evidence="projection")
        self.assertEqual(limited["rootEvidence"], "projection")
        self.assertEqual(limited["rawSelected"], [])
        self.assertEqual(limited["effectiveSuite"], TEST_IDS)
        self.assertIn("impact_projection_truncated", limited["fallback"]["causes"])

    def test_exact_capability_requires_a_genuine_root_beyond_the_prefix(self):
        with tempfile.TemporaryDirectory() as scratch:
            directory = Path(scratch)
            shadow.require_exact_root_capability(self.compiler, directory / "exact")
            compiler_report = shadow.compiler_report

            def projection_only(compiler, directory, arguments):
                return compiler_report(compiler, directory, arguments[:6])

            with mock.patch.object(shadow, "compiler_report", side_effect=projection_only):
                with self.assertRaisesRegex(ValueError, "did not supply exact impact root evidence"):
                    shadow.require_exact_root_capability(self.compiler, directory / "projection")

    def test_exact_root_must_echo_the_checked_owner(self):
        self.edit(INVOICE_REFERENCE, "+ 50", "+ 49")
        compiler_report = shadow.compiler_report

        def wrong_owner(compiler, directory, arguments):
            status, report = compiler_report(compiler, directory, arguments)
            report["result"]["root"]["declaration"]["path"] = "other.splash"
            return status, report

        with mock.patch.object(shadow, "compiler_report", side_effect=wrong_owner):
            report = self.proposal([INVOICE_REFERENCE])
        self.assertEqual(report["rawSelected"], [])
        self.assertIn("impact_root_evidence_mismatch", report["fallback"]["causes"])
        self.assertEqual(report["effectiveSuite"], TEST_IDS)

    def test_captured_identity_must_match_the_impact_replay(self):
        self.edit(INVOICE_REFERENCE, "+ 50", "+ 49")
        baseline = deepcopy(self.baseline)
        for lane in baseline["tests"][:2]:
            identity = lane["sourceCaptures"][0]["identity"]
            identity["sourceId"] = "splash-source-v1:sha256:" + "f" * 64
        report = propose(ROOT, self.candidate, self.compiler, [INVOICE_REFERENCE], baseline=baseline)
        self.assertEqual(report["rawSelected"], [])
        self.assertIn("impact_capture_identity_mismatch", report["fallback"]["causes"])

    def test_changed_staged_bytes_cannot_supply_root_evidence(self):
        self.edit(INVOICE_REFERENCE, "+ 50", "+ 49")
        baseline = deepcopy(self.baseline)
        for lane in baseline["tests"][:2]:
            lane["generatedInputs"][0]["data"] = "YWJj"
        report = propose(ROOT, self.candidate, self.compiler, [INVOICE_REFERENCE], baseline=baseline)
        self.assertEqual(report["rawSelected"], [])
        self.assertIn("unsupported_source_staging", report["fallback"]["causes"])

    def test_changed_grader_is_visible_without_executing_candidate_python(self):
        (self.candidate / INVOICE_GRADER).write_text("raise SystemExit('candidate harness was executed')\n")
        report = self.proposal([INVOICE_GRADER])
        self.assertEqual(report["rawSelected"], INVOICE_IDS)
        for test in report["tests"][:2]:
            self.assertEqual([r["kind"] for r in test["reasons"]], ["declared_input_changed"])
            self.assertIn("generated_input_unavailable", test["gaps"])
            evidence, = test["captures"]
            self.assertEqual(evidence["candidateRoot"]["reason"], "public_grader_differs_from_trusted_copy")


class ShadowScoringTest(unittest.TestCase):
    def test_unexpected_behavioral_and_ambiguous_failures_remain_visible(self):
        step = {"phase": "oracle", "fault": None, "exitCode": 1}
        failures = [
            (WAREHOUSE, "Warehouse VM 2.0 oracle: order 12 overships stock"),
            (GOVERNED, "unexpected host oracle exit"),
        ]
        observed = [
            ({"testId": test, "classification": classify(test, step, diagnostic, []),
              "steps": [step], "oracleStarted": True}, diagnostic)
            for test, diagnostic in failures
        ]
        self.assertEqual(expected_matches(observed, {"expectedFailureWitnesses": {}}), [GOVERNED, WAREHOUSE])
        output = {
            "fixture": "unexpected", "tests": [test for test, _ in observed],
            "monitors": [{"testId": NATIVE_MONITOR, "classification": "behavioral_failure"}],
            "probes": [{"testId": SURVIVOR_PROBE, "classification": "behavioral_failure"}],
            "survivedFixedSuite": False,
        }
        proposal = {"rawSelected": [GOVERNED], "fallback": {"required": True, "causes": ["open_world_dependencies"]}}
        result = measurements({"unexpected": {"proposal": proposal}}, [output])
        self.assertEqual(result["failureRecall"], {
            "numerator": 0, "denominator": 1, "value": 0.0, "availability": "partial_classification",
            "escapedFailures": [{"fixture": "unexpected", "testId": WAREHOUSE}],
        })
        self.assertEqual(result["unclassifiedOracleFailures"], [
            {"fixture": "unexpected", "testId": GOVERNED, "rawSelected": True},
        ])
        self.assertEqual(result["outsideAttributionOutcomeCounts"], {
            NATIVE_MONITOR: {"behavioral_failure": 1}, SURVIVOR_PROBE: {"behavioral_failure": 1},
        })

    def test_failed_baseline_has_no_candidate_recall(self):
        baseline = {
            "fixture": "baseline", "survivedFixedSuite": False, "monitors": [], "probes": [],
            "tests": [{"testId": WAREHOUSE, "classification": "behavioral_failure", "oracleStarted": True}],
        }
        proposal = {"rawSelected": [], "fallback": {"required": True, "causes": ["open_world_dependencies"]}}
        score = measurements({"baseline": {"proposal": proposal}}, [baseline])
        self.assertEqual(score["primaryOutcomeCounts"], {"behavioral_failure": 1})
        self.assertEqual(score["failureRecall"], {
            "numerator": 0, "denominator": 0, "value": None, "availability": "baseline_failed",
            "escapedFailures": [],
        })

    @unittest.skipIf(os.name == "nt", "requires a symlink without administrator privileges")
    def test_cyclic_output_locator_has_a_controlled_error(self):
        with tempfile.TemporaryDirectory() as folder:
            output = Path(folder) / "loop"
            output.symlink_to(output.name)
            command = [sys.executable, "-B", experiment.__file__, "--baseline", "0" * 40, "--output", str(output)]
            replay = subprocess.run(command, capture_output=True, check=False, timeout=30)
        self.assertEqual(replay.returncode, 2, replay.stderr)
        self.assertEqual(replay.stdout, b"")
        self.assertTrue(replay.stderr.startswith(b"public shadow experiment:"), replay.stderr)
        self.assertIn(os.fsencode(output), replay.stderr)
        self.assertNotIn(b"Traceback", replay.stderr)

    def test_harness_identity_is_bound_to_captured_bytes_and_detects_drift(self):
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            manifest = root / "manifest.json"
            manifest.write_bytes(b'{"fixtures":[]}')
            for name in experiment.HARNESS_FILES:
                (root / name).write_bytes(name.encode())
            with mock.patch.object(experiment, "FIXTURES", manifest):
                captured = manifest.read_bytes()
                identities = experiment.harness_evidence(captured)
                self.assertEqual(experiment.harness_evidence(manifest.read_bytes()), identities)
                manifest.write_bytes(b'{"fixtures":[{}]}')
                self.assertEqual(experiment.harness_evidence(captured), identities)
                self.assertNotEqual(experiment.harness_evidence(manifest.read_bytes()), identities)
                manifest.write_bytes(captured)
                (root / experiment.HARNESS_FILES[0]).write_bytes(b"changed")
                self.assertNotEqual(experiment.harness_evidence(captured), identities)

    def test_zero_behavioral_failures_make_recall_unavailable(self):
        result = measurements({}, [])
        self.assertIsNone(result["failureRecall"]["value"])
        self.assertEqual(result["failureRecall"]["availability"], "no_classified_behavioral_failures")

    def test_oracle_spawn_failure_does_not_count_as_a_run(self):
        with tempfile.TemporaryDirectory() as scratch:
            path = Path(scratch)
            recipe = {"testId": WAREHOUSE, "commands": [{
                "argv": [str(path / "missing-oracle")], "directory": ".", "environmentOverrides": {},
            }]}
            outcome, _ = replay_lane(recipe, path, {}, {}, path, "spawn", [])
        self.assertEqual(outcome["steps"][0]["fault"], "spawn_error")
        self.assertFalse(outcome["oracleStarted"])
        self.assertEqual(outcome["classification"], "infrastructure_ungraded")

    def test_governed_boundary_matches_the_named_capture(self):
        step = {"phase": "oracle", "fault": None, "exitCode": 1}
        captures = [
            {"entry": "commit.splash", "candidateVerification": {
                "status": "rejected", "diagnosticCodes": ["POLICY_VIOLATION"],
            }},
            {"entry": "read.splash", "candidateVerification": {
                "status": "verified", "diagnosticCodes": [],
            }},
        ]
        self.assertEqual(classify(GOVERNED, step, "commit.splash verification: safety errors (rejected)", captures),
                         "source_policy_rejected")
        self.assertEqual(classify(GOVERNED, step, "read.splash verification: unrelated failure", captures),
                         "unclassified_oracle_failure")

    def test_governed_replay_uses_the_embedded_compiler_outcome(self):
        inspected = [{
            "entry": "commit.splash", "candidateVerification": {
                "status": "rejected", "diagnosticCodes": ["POLICY_VIOLATION"],
            },
        }]
        recipe = {"testId": GOVERNED, "commands": [{
            "argv": ["oracle"], "directory": ".", "environmentOverrides": {},
        }]}
        step = {"phase": "oracle", "fault": None, "exitCode": 1, "elapsedNs": 1}
        cases = (
            ("verification: safety verification indeterminate", "source_indeterminate", "indeterminate", "disagrees"),
            ("analysis: type errors", "source_rejected", "rejected", "agrees"),
        )
        for stderr, want, status, comparison in cases:
            with self.subTest(stderr=stderr):
                diagnostic = "commit.splash " + stderr + " ([])\n"
                with mock.patch.object(experiment, "run_command", return_value=(step, diagnostic)):
                    actual, _ = replay_lane(recipe, Path("."), {}, {}, Path("."), "governed", inspected)
                self.assertEqual(actual["classification"], want)
                self.assertEqual(actual["governedSourceObservation"], {
                    "entry": "commit.splash", "phase": stderr.split(":")[0], "status": status,
                    "inspectionStatus": "rejected", "inspectionStatusAgreement": comparison,
                })

    def test_source_indeterminate_requires_evidence_at_the_failure_boundary(self):
        step = {"phase": "oracle", "fault": None, "exitCode": 2}
        capture = {"candidateVerification": {"status": "indeterminate", "diagnosticCodes": []}}
        self.assertEqual(classify(INVOICE_IDS[1], step, "source verification indeterminate", [capture]), "source_indeterminate")
        self.assertEqual(classify(INVOICE_IDS[1], step, "go executable not found", [capture]), "infrastructure_ungraded")


if __name__ == "__main__":
    unittest.main()
