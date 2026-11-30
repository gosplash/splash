"""Test the public test dependency attribution CLI."""

import base64
import hashlib
import json
import os
from pathlib import Path
import shlex
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

import public_test_attribution as attribution

ROOT = Path(__file__).resolve().parents[2]
CLI = ROOT / "benchmarks/compiler/public_test_attribution.py"
VM_INVOICE = "invoice.splash-vm.reference"
GO_INVOICE = "invoice.splash-go.reference"
VM_WAREHOUSE = "warehouse.vm2.oracle"
GOVERNED = "warehouse.governed.oracle"
INVOICE = Path("benchmarks/ttcs/invoice")
CASES = INVOICE / "oracle/cases.json"
GRADER = INVOICE / "grade.py"


class PublicTestAttributionTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        staging = tempfile.TemporaryDirectory()
        cls.addClassCleanup(staging.cleanup)
        cls.splash = Path(staging.name) / ("splash.exe" if os.name == "nt" else "splash")
        subprocess.run(
            ["go", "build", "-o", str(cls.splash), "./cmd/splash"],
            cwd=ROOT, check=True, timeout=120,
        )

    def report(self, *, repo=ROOT, compiler=None):
        script = repo / CLI.relative_to(ROOT)
        proc = subprocess.run(
            [sys.executable, "-B", str(script), "--splash", str(compiler or self.splash)],
            cwd=repo, capture_output=True, check=False, timeout=60,
        )
        self.assertEqual(proc.returncode, 0, proc.stderr.decode())
        self.assertEqual(proc.stderr, b"")
        return json.loads(proc.stdout), proc.stdout

    def suite_copy(self, report):
        staging = tempfile.TemporaryDirectory()
        self.addCleanup(staging.cleanup)
        repo = Path(staging.name)
        inputs = {Path(row["path"]) for test in report["tests"] for row in test["inputs"]}
        for path in inputs | {CLI.relative_to(ROOT)}:
            destination = repo / path
            destination.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(ROOT / path, destination)
        return repo

    def test_reference_invoice_links_the_generated_probe(self):
        report, _ = self.report()
        self.assertEqual(report["schemaVersion"], 1)
        self.assertTrue(report["requiresFullSuite"])
        invoice = lane(report, VM_INVOICE)
        self.assertEqual(len(invoice["caseLabels"]), 9)
        self.assertIn("half-cent rounds up", invoice["caseLabels"])
        driver, = invoice["generatedInputs"]
        self.assertEqual(driver["path"], "probe.splash")
        generated = base64.b64decode(driver["data"], validate=True)
        self.assertIn(b"module invoice_probe\nuse invoice as candidate\nfn main()", generated)
        self.assertEqual(driver["digest"], sha256(generated))
        capture, = invoice["sourceCaptures"]
        self.assertEqual(capture["sourceVerification"]["status"], "verified")
        self.assertEqual(capture["root"]["status"], "matched")
        self.assertEqual(capture["root"]["declaration"], {
            "path": "probe.splash", "module": "invoice_probe", "name": "main",
        })
        self.assertTrue(capture["identity"]["sourceId"].startswith("splash-source-v1:sha256:"))
        self.assertTrue(capture["identity"]["analysisId"].startswith("splash-analysis-v1:sha256:"))
        self.assertEqual(invoice["dependencies"]["completeness"], "unknown")
        self.assertEqual(invoice["dependencies"]["observed"], [])

    def test_stable_report_matches_checked_roots_and_roles(self):
        report, raw = self.report()
        self.assertEqual(raw, self.report()[1])
        self.assertEqual(report["inspectionCompiler"]["digest"], sha256(self.splash.read_bytes()))
        self.assertEqual([test["testId"] for test in report["tests"]], [VM_INVOICE, GO_INVOICE, VM_WAREHOUSE, GOVERNED])
        for test in report["tests"]:
            with self.subTest(test=test["testId"]):
                self.assertEqual(test["dependencies"]["completeness"], "unknown")
                self.assertEqual(test["dependencies"]["observed"], [])
                self.assertIn("actual_execution_and_transitive_reads", test["dependencies"]["unknowns"])
                self.assertIn("runtime_state_and_outputs", test["dependencies"]["unknowns"])
                for row in test["inputs"]:
                    self.assertEqual(row["evidence"], "declared")
                    self.assertEqual(row["digest"], sha256((ROOT / row["path"]).read_bytes()))
                for capture in test["sourceCaptures"]:
                    self.assertEqual(capture["root"]["status"], "matched")
                    self.assertEqual(capture["sourceVerification"]["status"], "verified")
        go_invoice = lane(report, GO_INVOICE)
        self.assertEqual(go_invoice["sourceCaptures"], lane(report, VM_INVOICE)["sourceCaptures"])
        artifact, = go_invoice["generatedArtifacts"]
        self.assertEqual(artifact["status"], "emitted")
        self.assertEqual(artifact["kind"], "go-executable-source")
        self.assertTrue(artifact["artifactId"].startswith("splash-artifact-v1:sha256:"))
        self.assertIn("native_build_receipt_and_executable", go_invoice["dependencies"]["unknowns"])
        warehouse = lane(report, VM_WAREHOUSE)
        self.assertEqual(warehouse["sourceCaptures"][0]["root"]["selector"], "warehouse.main")
        self.assertEqual(len(warehouse["caseLabels"]), 11)
        malformed = next(row for row in warehouse["declaredSubchecks"] if row["name"] == "malformed_source_rejection")
        self.assertEqual(malformed["verifiedRoot"], "intentionally_unavailable")
        governed = lane(report, GOVERNED)
        self.assertEqual(governed["compilerRole"], "inspection_only")
        self.assertIn("embedded_compiler_linkage", governed["dependencies"]["unknowns"])
        self.assertEqual([(c["root"]["selector"], c["root"]["invocationKind"]) for c in governed["sourceCaptures"]], [
            ("governed_read.stock", "tool"), ("governed_commit.main", "entry_function"),
            ("governed_shortage.main", "entry_function"),
        ])
        self.assertIn("missing approval", governed["caseLabels"])
        self.assertIn("shortage replay", governed["caseLabels"])
        self.assertEqual(
            {state["source"] for state in governed["declaredRuntimeState"]},
            {"examples/warehouse-governed/oracle.go"},
        )
        self.assertIn("fixed_clock_and_request_bound_approvals", {
            state["name"] for state in governed["declaredRuntimeState"]
        })

    def test_fixture_and_actual_generator_edits_change_staged_identity(self):
        baseline, _ = self.report()
        repo = self.suite_copy(baseline)
        old = lane(baseline, VM_INVOICE)
        cases = json.loads((repo / CASES).read_text())
        cases[0]["inputs"][0] += 1
        (repo / CASES).write_text(json.dumps(cases))
        different_cases = lane(self.report(repo=repo)[0], VM_INVOICE)
        self.assertNotEqual(input_digest(old, CASES), input_digest(different_cases, CASES))
        self.assertNotEqual(probe_digest(old), probe_digest(different_cases))
        self.assertNotEqual(probe_identity(old), probe_identity(different_cases))
        (repo / CASES).write_bytes((ROOT / CASES).read_bytes())
        original = (repo / GRADER).read_text()
        modified = original.replace('"module invoice_probe",', '"module invoice_probe", "// test generator edit",')
        self.assertNotEqual(original, modified)
        (repo / GRADER).write_text(modified)
        different_generator = lane(self.report(repo=repo)[0], VM_INVOICE)
        self.assertNotEqual(input_digest(old, GRADER), input_digest(different_generator, GRADER))
        self.assertEqual(input_digest(old, CASES), input_digest(different_generator, CASES))
        self.assertNotEqual(probe_digest(old), probe_digest(different_generator))
        self.assertNotEqual(probe_identity(old), probe_identity(different_generator))
        self.assertIn(b"// test generator edit", base64.b64decode(different_generator["generatedInputs"][0]["data"]))

    def test_changed_invoice_staging_keeps_only_checked_mappings(self):
        baseline, _ = self.report()
        repo = self.suite_copy(baseline)
        grader = repo / GRADER
        original = grader.read_text()
        changed = original.replace("use invoice as candidate", "use priced_invoice as candidate")
        changed = changed.replace('directory / "invoice.splash"', 'directory / "priced_invoice.splash"')
        self.assertNotEqual(original, changed)
        grader.write_text(changed)
        report, _ = self.report(repo=repo)
        for test_id in (VM_INVOICE, GO_INVOICE):
            entry = lane(report, test_id)
            capture, = entry["sourceCaptures"]
            self.assertEqual(capture["root"]["status"], "matched")
            self.assertEqual(capture["sourceVerification"]["status"], "verified")
            self.assertEqual(capture["stagedInputs"], [{"path": "probe.splash", "generated": True}])
            self.assertIn("public_grader_staged_source_mapping", entry["dependencies"]["unknowns"])

    @unittest.skipIf(os.name == "nt", "requires a symlink without administrator privileges")
    def test_redirected_public_source_is_unavailable(self):
        baseline, _ = self.report()
        repo = self.suite_copy(baseline)
        entry_path = Path("examples/warehouse-vm2/main.splash")
        entry = repo / entry_path
        unlisted = entry.with_name("unlisted.splash")
        entry.rename(unlisted)
        for target in (unlisted.name, entry.name):
            with self.subTest(target=target):
                entry.symlink_to(target)
                try:
                    report, _ = self.report(repo=repo)
                    warehouse = lane(report, VM_WAREHOUSE)
                    declared = next(row for row in warehouse["inputs"] if row["path"] == entry_path.as_posix())
                    self.assertEqual(declared["status"], "unavailable")
                    self.assertNotIn("digest", declared)
                    capture, = warehouse["sourceCaptures"]
                    self.assertEqual(capture["root"]["status"], "unavailable")
                finally:
                    entry.unlink()

    def test_emission_provenance_fields_and_manifests_agree(self):
        with tempfile.TemporaryDirectory() as folder:
            entry = Path(folder) / "main.splash"
            entry.write_text("module fixture\nfn main() {}\n")
            capture = attribution.inspect_capture(
                self.splash, entry.parent, entry.name, "fixture.main", "entry_function", [],
            )
            self.assertEqual(capture["root"]["status"], "matched")
            compiler_digest = sha256(self.splash.read_bytes())
            rc, baseline = attribution.compiler_report(
                self.splash, entry.parent, ["emit", entry.name, "--json", "--executable"],
            )
            self.assertEqual(rc, 0)
            self.assertEqual(attribution.emitted_go(self.splash, entry.parent, capture, compiler_digest)["status"], "emitted")
            changes = (
                ("verification", "effectCoverage", "incomplete"),
                ("verification", "verificationId", "splash-verification-v1:sha256:" + "f" * 64),
                ("artifact", "artifactId", "splash-artifact-v1:sha256:" + "f" * 64),
            )
            for section, key, replacement in changes:
                with self.subTest(field=key):
                    emitted = {**baseline, section: {**baseline[section], key: replacement}}
                    with mock.patch.object(attribution, "compiler_report", return_value=(0, emitted)):
                        actual = attribution.emitted_go(self.splash, entry.parent, capture, compiler_digest)
                    self.assertEqual(actual["status"], "unavailable")
                    self.assertEqual(actual["reason"], "emission_provenance_mismatch")

    def test_missing_and_rejected_roots_are_not_linked(self):
        baseline, _ = self.report()
        repo = self.suite_copy(baseline)
        entry = repo / "examples/warehouse-vm2/main.splash"
        entry.write_text("module warehouse\nfn another() {}\n")
        capture, = lane(self.report(repo=repo)[0], VM_WAREHOUSE)["sourceCaptures"]
        self.assertEqual(capture["sourceVerification"]["status"], "verified")
        self.assertIsNotNone(capture["identity"])
        self.assertEqual(capture["root"]["reason"], "checked_root_unavailable")
        self.assertEqual(capture["root"]["diagnosticCodes"], ["FUNCTION_NOT_FOUND"])
        self.assertNotIn("declaration", capture["root"])

        entry.write_text('module warehouse\nfn main() { let id: Int = "invalid" }\n')
        capture, = lane(self.report(repo=repo)[0], VM_WAREHOUSE)["sourceCaptures"]
        self.assertEqual(capture["sourceVerification"]["status"], "rejected")
        self.assertEqual(capture["root"]["reason"], "source_not_verified")
        self.assertNotIn("declaration", capture["root"])

        entry.unlink()
        capture, = lane(self.report(repo=repo)[0], VM_WAREHOUSE)["sourceCaptures"]
        self.assertEqual(capture["sourceVerification"]["status"], "unavailable")
        self.assertEqual(capture["root"]["reason"], "required_staged_input_unavailable")

    @unittest.skipIf(os.name == "nt", "requires a POSIX script executable")
    def test_mismatched_compiler_measurement_and_root_capture_are_detected(self):
        with tempfile.TemporaryDirectory() as temp:
            shim = Path(temp) / "splash"
            shim.write_text(f"#!/bin/sh\nexec {shlex.quote(str(self.splash))} \"$@\"\n")
            shim.chmod(0o700)
            report, _ = self.report(compiler=shim)
            self.assertEqual(report["inspectionCompiler"]["digest"], sha256(shim.read_bytes()))
            self.assertNotEqual(report["inspectionCompiler"]["digest"], sha256(self.splash.read_bytes()))
            artifact, = lane(report, GO_INVOICE)["generatedArtifacts"]
            self.assertEqual(artifact["reason"], "emission_provenance_mismatch")

            shim.write_text(
                f"#!{sys.executable}\n"
                "import json, subprocess, sys\n"
                f"result = subprocess.run([{str(self.splash)!r}, *sys.argv[1:]], capture_output=True)\n"
                "if sys.argv[1] == 'inspect':\n"
                "    report = json.loads(result.stdout)\n"
                "    if sys.argv[2] == 'read.splash':\n"
                "        report['identity']['analysisId'] = 'splash-analysis-v1:sha256:' + 'f' * 64\n"
                "    elif sys.argv[2] == 'commit.splash':\n"
                "        report['contract']['declaration']['file'] = 'other.splash'\n"
                "    print(json.dumps(report))\n"
                "else:\n"
                "    sys.stdout.buffer.write(result.stdout)\n"
                "sys.exit(result.returncode)\n"
            )
            report, _ = self.report(compiler=shim)
            affected = lane(report, GOVERNED)["sourceCaptures"]
            self.assertEqual(affected[0]["root"]["reason"], "capture_identity_mismatch")
            self.assertNotIn("declaration", affected[0]["root"])
            self.assertEqual(affected[1]["root"]["reason"], "checked_root_locator_mismatch")
            self.assertEqual(affected[2]["root"]["status"], "matched")

    def test_report_commands_replay_the_public_oracles(self):
        report, _ = self.report()
        with tempfile.TemporaryDirectory() as temp:
            replacements = {
                "{splash}": str(self.splash),
                "{governedOracle}": str(Path(temp) / ("warehouse-governed-oracle" + self.splash.suffix)),
                "python3": sys.executable,
            }
            expected = {
                VM_INVOICE: b"accepted 9 cases", GO_INVOICE: b"accepted 9 cases",
                VM_WAREHOUSE: b"Graded 11 orders", GOVERNED: b"warehouse-governed-v1",
            }
            for test in report["tests"]:
                with self.subTest(test=test["testId"]):
                    for command in test["commands"]:
                        result = subprocess.run(
                            [replacements.get(arg, arg) for arg in command["argv"]],
                            cwd=ROOT / command["directory"], capture_output=True, check=False, timeout=120,
                            env={**os.environ, **command["environmentOverrides"]},
                        )
                        self.assertEqual(result.returncode, 0, result.stderr.decode())
                        self.assertEqual(result.stderr, b"")
                    self.assertIn(expected[test["testId"]], result.stdout)


def lane(report, test_id):
    return next(test for test in report["tests"] if test["testId"] == test_id)


def sha256(data):
    return "sha256:" + hashlib.sha256(data).hexdigest()


def input_digest(test, path):
    return next(row["digest"] for row in test["inputs"] if row["path"] == path.as_posix())


def probe_identity(test):
    return test["sourceCaptures"][0]["identity"]


def probe_digest(test):
    return test["generatedInputs"][0]["digest"]


if __name__ == "__main__":
    unittest.main()
