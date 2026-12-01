"""Verify failure accounting and exact-root selection for the aggregate shadow cohort."""

import copy
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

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
    def test_prepare_only_stops_before_replay(self):
        with TemporaryDirectory() as directory:
            output = Path(directory)
            proposal = {"baseline": {}, "controls": []}
            with (patch.object(shadow.conformance, "file_sha256", return_value="pinned"),
                  patch.object(shadow.conformance.embedding, "build_consumer", return_value=output / "consumer"),
                  patch.object(shadow, "prepare", return_value=proposal),
                  patch.object(shadow, "prepare_runtime_inputs"),
                  patch.object(shadow, "verify_prepared_runtime_inputs"),
                  patch.object(shadow, "replay", side_effect=AssertionError("runtime dispatched"))):
                receipt = shadow.run(output / "splash", output, prepare_only=True)
            self.assertEqual(receipt["mode"], "prepare_only")
            self.assertEqual(receipt["replayStatus"], "not_run")
            self.assertTrue(receipt["requiresFullReplay"])
            self.assertEqual({path.name for path in output.iterdir()}, {"proposal.json", "preparation.json"})

    def test_receipt_rechecks_prepared_bytes_after_the_last_control(self):
        with TemporaryDirectory() as scratch:
            root = Path(scratch)
            directory = root / "base"
            directory.mkdir()
            source = directory / "main.splash"
            source.write_text("test source")
            artifact = directory / "application.spb"
            artifact.write_bytes(b"original artifact")
            consumer = root / "consumer"
            consumer.write_bytes(b"original consumer")
            consumer_digest = shadow.conformance.file_sha256(consumer)
            proposal = {"baseline": {"filesSha256": shadow.conformance.staged_sources(directory),
                                     "executionInputs": {"vm-artifact": {
                                         "closedArtifactSha256": shadow.conformance.file_sha256(artifact)}}},
                        "controls": []}
            shadow.verify_prepared_runtime_inputs(root, proposal, consumer, consumer_digest)
            for changed, reason in ((source, "sources"), (artifact, "artifact"), (consumer, "consumer")):
                original = changed.read_bytes()
                changed.write_bytes(b"changed")
                with self.subTest(changed=changed.name), self.assertRaisesRegex(ValueError, reason):
                    shadow.verify_prepared_runtime_inputs(root, proposal, consumer, consumer_digest)
                changed.write_bytes(original)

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

    def test_prepared_eligibility_checks_all_measured_inputs(self):
        files = {"main.splash": "main-digest", "values.splash": "values-digest"}
        runtime = {"executableSha256": "runtime", "closedArtifactSha256": "artifact"}
        baseline = {"filesSha256": files, "outputBytes": 11, "executionInputs": {"vm-artifact": runtime}}
        identity = {"sourceId": "source", "analysisId": "analysis"}
        candidate = {
            **baseline,
            "filesSha256": {**files, "unrelated.splash": "outside"},
            "sourceSelection": "unaffected",
            "baseIdentity": identity,
            "candidateIdentity": identity,
        }
        decide = lambda item: shadow.prepared_eligibility(baseline, item, "vm-artifact")
        self.assertEqual(decide(candidate)["decision"], "eligible")
        for change, reason in (
            ({"outputBytes": 10}, "output_budget_changed"),
            ({"candidateIdentity": None}, "capture_identity_unavailable"),
            ({"candidateIdentity": {**identity, "sourceId": "other"}}, "capture_identity_changed"),
            ({"filesSha256": {**files, "values.splash": "changed"}}, "captured_source_bytes_changed"),
            ({"executionInputs": {}}, "execution_inputs_unavailable"),
            ({"executionInputs": {"vm-artifact": {"executableSha256": "runtime"}}}, "execution_inputs_unavailable"),
            ({"executionInputs": {"vm-artifact": {**runtime, "executableSha256": "other"}}}, "executable_changed"),
            ({"executionInputs": {"vm-artifact": {**runtime, "closedArtifactSha256": "other"}}}, "closed_artifact_changed"),
        ):
            with self.subTest(change=change):
                result = decide({**candidate, **change})
                self.assertEqual(result["decision"], "fallback")
                self.assertIn(reason, result["reasons"])
        self.assertEqual(decide({**candidate, "sourceSelection": "selected"})["decision"], "required")
        self.assertEqual(decide({**candidate, "sourceSelection": "unavailable"})["decision"], "fallback")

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
