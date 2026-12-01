"""Verify failure accounting and exact-root selection for the aggregate shadow cohort."""

import copy
import unittest

import closed_aggregate_shadow as shadow


def report_for(base="not_affected", candidate="not_affected"):
    def side(membership):
        return {"status": "matched", "complete": True, "membership": membership}
    return {
        "schemaVersion": 1,
        "base": {"verdict": "verified"},
        "candidate": {"verdict": "verified"},
        "result": {
            "coverage": {"complete": True},
            "root": {
                "declaration": {"path": "main.splash", "module": "closed_probe", "name": "main", "kind": "function"},
                "base": side(base),
                "candidate": side(candidate),
            },
        },
    }


class AggregateShadowTest(unittest.TestCase):
    def test_considers_both_root_captures(self):
        self.assertEqual(shadow.source_selection(report_for("affected")), "selected")
        self.assertEqual(shadow.source_selection(report_for(candidate="affected")), "selected")
        self.assertEqual(shadow.source_selection(report_for()), "unaffected")

    def test_unknown_or_mismatched_root_requires_fallback(self):
        for keys, value in (
            (("result", "root", "base", "complete"), False),
            (("result", "root", "candidate", "membership"), "widened"),
            (("result", "root", "declaration", "module"), "other"),
            (("result", "coverage", "complete"), False),
            (("candidate", "verdict"), "rejected"),
            (("result",), None),
        ):
            with self.subTest(keys=keys):
                report = copy.deepcopy(report_for())
                current = report
                for key in keys[:-1]:
                    current = current[key]
                current[keys[-1]] = value
                self.assertEqual(shadow.source_selection(report), "unavailable")

    def test_missing_or_malformed_impact_is_unavailable(self):
        for report in (None, {}, {"schemaVersion": 1}, {"schemaVersion": 1, "base": None}):
            with self.subTest(report=report):
                self.assertEqual(shadow.source_selection(report), "unavailable")

    def test_replayed_fallback_does_not_hide_raw_miss(self):
        rows = [
            {"control": "arithmetic", "lane": "vm-source", "sourceSelection": "selected", "fallback": None,
             "baselineStatus": "passed", "candidateStatus": "failed"},
            {"control": "output-limit", "lane": "vm-artifact", "sourceSelection": "unaffected",
             "fallback": "output_budget_changed", "baselineStatus": "passed", "candidateStatus": "failed"},
            {"control": "unrelated", "lane": "vm-source", "sourceSelection": "unaffected", "fallback": None,
             "baselineStatus": "passed", "candidateStatus": "passed"},
            {"control": "unavailable", "lane": "vm-source", "sourceSelection": "unavailable",
             "fallback": "source_impact_unavailable", "baselineStatus": "unavailable", "candidateStatus": "failed"},
        ]
        summary = shadow.summarize(rows)
        self.assertEqual(summary["rawFailureRecall"], {"selected": 1, "observed": 2})
        self.assertEqual(summary["failureRecallWithFallback"], {"selected": 2, "observed": 2})
        self.assertEqual(summary["unscoredPairs"], 1)
        self.assertEqual(summary["rawMisses"], [{"control": "output-limit", "lane": "vm-artifact"}])

    def test_expected_fault_requires_exit_and_lane_diagnostic(self):
        observed = {"stdout": "ready\n1\n", "stderr": "", "execution": {"exitCode": 0}}
        expected = b"ready\n1\n"
        fault = b"SPLASH_VM_OUTPUT_LIMIT"
        self.assertFalse(shadow.matches_control(observed, "vm-artifact", expected, fault))
        observed["execution"]["exitCode"] = 1
        observed["stderr"] = fault.decode()
        self.assertTrue(shadow.matches_control(observed, "vm-source", expected, fault))
        self.assertFalse(shadow.matches_control(observed, "vm-artifact", expected, fault))

    def test_all_pass_has_no_failure_recall(self):
        self.assertIsNone(shadow.summarize([])["rawFailureRecall"])


if __name__ == "__main__":
    unittest.main()
