"""Checks on the runtime evidence matrix's denominator and status rules."""

import subprocess
import unittest

import runtime_conformance as conformance


class RuntimeMatrixTest(unittest.TestCase):
    def test_selection_keeps_the_full_denominator(self):
        seen = []
        rows = conformance.run_matrix(
            {"vm-source"}, lambda lane, case: seen.append((lane, case)),
        )
        self.assertEqual(len(rows), len(conformance.LANES) * len(conformance.CASES))
        self.assertEqual(len({(row["lane"], row["case"]) for row in rows}), len(rows))
        actual = {(row["lane"], row["case"]): row["status"] for row in rows}
        self.assertEqual(actual["vm-source", "warehouse.vm2"], "passed")
        self.assertEqual(actual["vm-source", "governed.batch-commit"], "unsupported")
        self.assertEqual(actual["go-build", "warehouse.vm2"], "unsupported")
        self.assertEqual(actual["vm-source", "arithmetic.float"], "unsupported")
        self.assertEqual(actual["go-build", "arithmetic.float"], "not_run")
        self.assertEqual(actual["go-build", "invoice.reference"], "not_run")
        self.assertEqual(set(seen), {key for key, status in actual.items() if status == "passed"})
        self.assertEqual(sum(conformance.summarize(rows).values()), len(rows))

    def test_failed_case_keeps_other_results(self):
        def run_case(_lane, case):
            if case == "invoice.reference":
                raise ValueError("independent oracle disagreed")
            if case == "invoice.edited":
                raise subprocess.TimeoutExpired("compiler", 1)

        rows = conformance.run_matrix({"vm-source"}, run_case)
        actual = {row["case"]: row for row in rows if row["lane"] == "vm-source"}
        self.assertEqual(actual["invoice.reference"]["status"], "failed")
        self.assertEqual(actual["invoice.reference"]["detail"], "independent oracle disagreed")
        self.assertEqual(actual["invoice.edited"]["status"], "failed")
        self.assertEqual(actual["warehouse.vm2"]["status"], "passed")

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

    def test_unrecognized_accepted_sku_is_an_oracle_failure(self):
        fixture = {
            "inventory": [[17, 5, 0]],
            "orders": [{"id": 1, "allow_partial": True, "lines": [[99, 1, 20]]}],
        }
        report = {
            "initial": [[17, 5, 0]],
            "orders": [{
                "id": 1, "inventory": [[17, 5, 0]], "pricing": [0, 0, 0, 0, 0],
                "lines": [[1, 99, 1, 20, 0, 0, 1, "backordered"]],
            }],
        }
        with self.assertRaisesRegex(ValueError, "unknown SKU"):
            conformance.warehouse.check_conservation(fixture, report)


if __name__ == "__main__":
    unittest.main()
