"""Checks on the runtime evidence matrix's denominator and status rules."""

import hashlib
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

import runtime_conformance as conformance


class RuntimeMatrixTest(unittest.TestCase):
    def test_selection_keeps_the_full_denominator(self):
        seen = []
        rows = conformance.run_matrix(
            {"vm-source"}, lambda lane, case, evidence: seen.append((lane, case)),
        )
        self.assertEqual(len(rows), len(conformance.LANES) * len(conformance.CASES))
        self.assertEqual(len({(row["lane"], row["case"]) for row in rows}), len(rows))
        actual = {(row["lane"], row["case"]): row["status"] for row in rows}
        self.assertEqual(actual["vm-source", "closed.aggregates"], "passed")
        self.assertEqual(actual["vm-source", "governed.batch-commit"], "unsupported")
        self.assertEqual(actual["go-build", "closed.aggregates"], "unsupported")
        self.assertEqual(actual["vm-source", "arithmetic.float"], "unsupported")
        self.assertEqual(actual["go-build", "arithmetic.float"], "not_run")
        self.assertEqual(actual["go-build", "invoice.reference"], "not_run")
        self.assertEqual(set(seen), {key for key, status in actual.items() if status == "passed"})
        self.assertEqual(sum(conformance.summarize(rows).values()), len(rows))

    def test_failed_case_keeps_other_results(self):
        def run_case(_lane, case, evidence):
            evidence["observed"] = case
            if case == "invoice.reference":
                raise ValueError("independent oracle disagreed")
            if case == "invoice.edited":
                raise subprocess.TimeoutExpired("compiler", 1)

        rows = conformance.run_matrix({"vm-source"}, run_case)
        actual = {row["case"]: row for row in rows if row["lane"] == "vm-source"}
        self.assertEqual(actual["invoice.reference"]["status"], "failed")
        self.assertEqual(actual["invoice.reference"]["detail"], "independent oracle disagreed")
        self.assertEqual(actual["invoice.reference"]["evidence"], {"observed": "invoice.reference"})
        self.assertNotIn("evidence", actual["arithmetic.float"])
        self.assertEqual(actual["invoice.edited"]["status"], "failed")
        self.assertEqual(actual["closed.aggregates"]["status"], "passed")

    def test_no_matching_or_skipped_go_test_is_not_a_pass(self):
        name = "TestExact"
        package = "gosplash.dev/splash/internal/compiler"
        package_pass = {"Action": "pass", "Package": package}
        run = {"Action": "run", "Package": package, "Test": name}
        exact_pass = {"Action": "pass", "Package": package, "Test": name}
        other_pass = {**exact_pass, "Test": "TestOther"}
        skip = {**exact_pass, "Action": "skip"}
        for events in (
            [package_pass],
            [exact_pass, package_pass],
            [run, other_pass, package_pass],
            [run, skip, package_pass],
            [run, exact_pass],
        ):
            with self.subTest(events=events):
                with self.assertRaises(ValueError):
                    conformance.require_go_test_pass(events, name)
        conformance.require_go_test_pass([run, exact_pass, package_pass], name)


    def test_required_host_subtests_must_run(self):
        package = "gosplash.dev/splash/internal/compiler"
        parent = "TestDurable"

        def events(name):
            return [{"Action": action, "Test": name, "Package": package} for action in ("run", "pass")]

        partial = [*events(parent), {"Action": "pass", "Package": package}]
        with self.assertRaises(ValueError):
            conformance.require_go_test_pass(partial, parent, ("default", "one_host_call"))
        full = [*events(parent), *events(parent + "/default"), *events(parent + "/one_host_call"), partial[-1]]
        conformance.require_go_test_pass(full, parent, ("default", "one_host_call"))

    def test_observation_binds_exact_executable_artifact_and_output(self):
        with tempfile.TemporaryDirectory() as directory:
            stage = Path(directory)
            executable, artifact = stage / "runtime", stage / "application.spb"
            executable.write_bytes(b"fixture executable")
            artifact.write_bytes(b"fixture bytecode")
            evidence = {}
            result = subprocess.CompletedProcess([], 0, stdout=b"42\n", stderr=b"")
            with patch.object(conformance.embedding, "execute", return_value=result):
                output = conformance.observe_execution([executable, artifact], stage, evidence, artifact=artifact)
            self.assertEqual(output, b"42\n")
            self.assertEqual(evidence["execution"], {
                "executableSha256": hashlib.sha256(b"fixture executable").hexdigest(),
                "closedArtifactSha256": hashlib.sha256(b"fixture bytecode").hexdigest(),
                "stdoutSha256": hashlib.sha256(b"42\n").hexdigest(),
                "exitCode": 0,
            })

            def changed_artifact(*_args, **_options):
                artifact.write_bytes(b"changed bytecode")
                return result

            evidence = {}
            with patch.object(conformance.embedding, "execute", side_effect=changed_artifact):
                with self.assertRaisesRegex(ValueError, "execution input changed"):
                    conformance.observe_execution([executable, artifact], stage, evidence, artifact=artifact)
            self.assertNotIn("execution", evidence)

    def test_frozen_inputs_are_checked_before_dispatch(self):
        with tempfile.TemporaryDirectory() as directory:
            stage = Path(directory)
            executable, artifact = stage / "runtime", stage / "application.spb"
            for target in ("executableSha256", "closedArtifactSha256"):
                with self.subTest(target=target):
                    executable.write_bytes(b"runtime")
                    artifact.write_bytes(b"artifact")
                    expected = {
                        "executableSha256": hashlib.sha256(b"runtime").hexdigest(),
                        "closedArtifactSha256": hashlib.sha256(b"artifact").hexdigest(),
                    }
                    expected[target] = hashlib.sha256(b"earlier bytes").hexdigest()
                    evidence = {}
                    with patch.object(conformance.embedding, "execute") as execute:
                        with self.assertRaisesRegex(ValueError, "frozen proposal"):
                            conformance.observe_command([executable, artifact], stage, evidence, artifact=artifact,
                                                        expected_inputs=expected)
                        execute.assert_not_called()
                    self.assertNotIn("execution", evidence)

    def test_failed_execution_retains_observation(self):
        with tempfile.TemporaryDirectory() as directory:
            stage = Path(directory)
            executable = stage / "runtime"
            executable.write_bytes(b"fixture executable")
            evidence = {}
            result = subprocess.CompletedProcess([], 1, stdout=b"partial\n", stderr=b"fixture fault")
            with patch.object(conformance.embedding, "execute", return_value=result):
                with self.assertRaisesRegex(ValueError, "fixture fault"):
                    conformance.observe_execution([executable], stage, evidence)
            self.assertEqual(evidence["execution"]["exitCode"], 1)
            self.assertEqual(evidence["execution"]["stdoutSha256"], hashlib.sha256(b"partial\n").hexdigest())

    def test_timed_out_execution_retains_partial_observation(self):
        with tempfile.TemporaryDirectory() as directory:
            stage = Path(directory)
            executable = stage / "runtime"
            executable.write_bytes(b"fixture executable")
            evidence = {}
            timeout = subprocess.TimeoutExpired([executable], 1, output=b"partial\n")
            with patch.object(conformance.embedding, "execute", side_effect=timeout):
                with self.assertRaises(subprocess.TimeoutExpired):
                    conformance.observe_execution([executable], stage, evidence)
            self.assertTrue(evidence["execution"]["timedOut"])
            self.assertIsNone(evidence["execution"]["exitCode"])
            self.assertEqual(evidence["execution"]["stdoutSha256"], hashlib.sha256(b"partial\n").hexdigest())

    def test_timed_out_go_test_retains_partial_events(self):
        evidence = {}
        timeout = subprocess.TimeoutExpired(["go", "test"], 1, output=b"partial events\n")
        with patch.object(conformance.embedding, "execute", side_effect=timeout):
            with self.assertRaises(subprocess.TimeoutExpired):
                conformance.go_host_case("TestFixture", evidence)
        self.assertTrue(evidence["goTest"]["timedOut"])
        self.assertIsNone(evidence["goTest"]["exitCode"])
        self.assertEqual(evidence["goTest"]["eventStreamSha256"], hashlib.sha256(b"partial events\n").hexdigest())

    def test_rounding_control_compares_every_field(self):
        cases = conformance.invoice.read_cases(conformance.INVOICE / "oracle/cases.json")
        differences = {
            "half-cent rounds up": [1, 0, 1],
            "above half-cent rounds up": [1, 0, 1],
            "aggregate before rounding": [6, 1, 5],
        }
        actual = [str(value) for case in cases for value in differences.get(case["name"], case["expected"])]
        check_output = conformance.invoice.check_conformance_output
        check_output("\n".join(actual).encode(), cases, expect_rounding_failure=True)
        actual[-1] = "42"
        with self.assertRaisesRegex(ValueError, "maximum inputs"):
            check_output("\n".join(actual).encode(), cases, expect_rounding_failure=True)


if __name__ == "__main__":
    unittest.main()
