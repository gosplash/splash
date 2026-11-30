"""Contracts for the typed Warehouse shadow calibration."""

import base64
import json
import unittest

import public_typed_warehouse_calibration as calibration
from public_test_attribution import digest, manifest_identity
from public_typed_warehouse_grading import bind_artifact, native_grade_status, transcript_failure_witness


TESTS = (
    "test_distinct_orders_and_stock_rejection_share_admitted_artifact",
    "test_two_workers_and_restart_commit_once",
    "test_worker_loses_reply_after_commit",
    "test_worker_loses_reply_before_commit",
    "test_wrong_order_issued_target_and_grant_never_reach_store",
    "test_wrong_pin_never_reaches_adapter",
)
SUITE = "test_worker_integration.TypedDurableWorkerTests"
SEPARATOR = "-" * 70
RECEIPT_FAILURE = """  File "/scratch/examples/warehouse-durable-reservation/test_worker_integration.py", line 175, in assert_committed
    self.assertEqual(json.loads(stdout), {
AssertionError: worker result differs
  {'consumption': 'consumed',
   'error': None,
   'result': {'outcome': 'committed',
-             'receipt': {'id': 101,
?                               --

+             'receipt': {'id': 1,
                          'lines': [{'quantity': 3, 'sku': 2307},
                                    {'quantity': 4, 'sku': 1412}]}},
   'state': 'committed'}
"""


STOCK_FAILURE = '''  File "/scratch/examples/warehouse-durable-reservation/test_worker_integration.py", line 301, in test_distinct_orders_and_stock_rejection_share_admitted_artifact
    self.assertEqual(self.read_database()[0], {1412: 4, 2307: 5})
AssertionError: {1412: 4, 2307: 6} != {1412: 4, 2307: 5}
- {1412: 4, 2307: 6}
?                 ^

+ {1412: 4, 2307: 5}
?                 ^
'''


def diagnostics(failures=None, *, qualified_method=False):
    failures = failures or {}
    names = {test: f"{test} ({SUITE}{'.' + test if qualified_method else ''})" for test in TESTS}
    rows = [f"{name} ... {'FAIL' if test in failures else 'ok'}" for test, name in names.items()]
    for test, failure in failures.items():
        rows.extend(("", "=" * 70, "FAIL: " + names[test], SEPARATOR, failure.rstrip()))
    summary = f"FAILED (failures={len(failures)})" if failures else "OK"
    rows.extend(("", SEPARATOR, "Ran 6 tests in 0.123s", "", summary, ""))
    return "\n".join(rows)


def step(code, fault=None):
    return {"exitCode": code, "phase": "oracle", "fault": fault}


class TypedWarehouseCalibrationTest(unittest.TestCase):
    def test_exact_receipt_diffs_are_classified_as_one_behavioral_result(self):
        modern_traceback = RECEIPT_FAILURE.replace(
            "AssertionError:",
            "    ~~~~~~~~~~~~~~~~^^^^^^^^^^^^^^^^^^^^^^\n"
            '        "state": "committed", "consumption": "consumed", "result": RECEIPT, "error": None,\n'
            "        ^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^\n"
            "    })\n    ^^\nAssertionError:",
        )
        for qualified, failure in ((False, RECEIPT_FAILURE), (True, modern_traceback)):
            with self.subTest(qualified=qualified):
                failures = {TESTS[0]: failure, TESTS[1]: failure}
                result = calibration.classify_replay(step(1), diagnostics(failures, qualified_method=qualified))
                self.assertEqual(result["classification"], "behavioral_failure")
                self.assertEqual(result["witnesses"], [
                    {"test": test, "kind": "committed_receipt_id", "expected": 1, "observed": 101}
                    for test in (TESTS[0], TESTS[1])
                ])

    def test_failure_with_extra_diff_or_unrecognized_assertion_is_ungraded(self):
        extra_diff = RECEIPT_FAILURE.replace("   'state': 'committed'", "- 'state': 'wrong'\n+ 'state': 'committed'")
        for failures in (
            {TESTS[0]: extra_diff},
            {TESTS[0]: RECEIPT_FAILURE, TESTS[1]: "AssertionError: unexpected worker exit"},
            {TESTS[0]: RECEIPT_FAILURE.replace("in assert_committed", "in different_assertion")},
        ):
            with self.subTest(failures=tuple(failures)):
                result = calibration.classify_replay(step(1), diagnostics(failures))
                self.assertEqual(result, {"classification": "unclassified_oracle_failure", "witnesses": []})

    def test_stock_control_requires_the_exact_read_only_sql_failure(self):
        expected = {"test": TESTS[0], "kind": "persisted_stock_2307", "expected": 5, "observed": 6}
        result = calibration.classify_replay(step(1), diagnostics({TESTS[0]: STOCK_FAILURE}))
        self.assertEqual(result, {"classification": "behavioral_failure", "witnesses": [expected]})
        for failures in (
            {TESTS[1]: STOCK_FAILURE},
            {TESTS[0]: STOCK_FAILURE.replace("self.read_database()[0]", "reported_stock")},
            {TESTS[0]: STOCK_FAILURE.replace("- {1412: 4, 2307: 6}", "- {1412: 3, 2307: 6}")},
            {TESTS[0]: STOCK_FAILURE, TESTS[1]: "AssertionError: unexpected worker exit"},
        ):
            report = calibration.classify_replay(step(1), diagnostics(failures))
            self.assertEqual(report, {"classification": "unclassified_oracle_failure", "witnesses": []})

    def test_unmodeled_runtime_attribution_requires_open_world_fallback(self):
        fixture = {"name": "unmodeled-runtime-print", "edit": {"path": "internal/vm/vm.go"}}
        comparison = {"captures": [{"status": "unchanged"}], "reasons": [], "gaps": ["open_world_dependencies"]}
        self.assertTrue(calibration.attribution_matches(fixture, comparison))
        self.assertFalse(calibration.attribution_matches(fixture, dict(comparison, gaps=[])))
        self.assertFalse(calibration.attribution_matches(fixture, dict(comparison, reasons=[{"kind": "changed"}])))

    def test_compiler_cohort_retains_the_previous_fixture_inventories(self):
        manifest = calibration.read_manifest(calibration.MANIFEST.read_bytes())
        names = [fixture["name"] for fixture in manifest["fixtures"]]
        self.assertEqual(names[:4], ["baseline", "promotion-lineage", "receipt-presentation", "source-quote"])
        self.assertEqual(names[4:6], ["sqlite-stock", "unmodeled-runtime-print"])
        self.assertEqual(names[6:], ["unmodeled-compiler-lowering"])
        fixture = manifest["fixtures"][-1]
        comparison = {"captures": [{"status": "unchanged"}], "reasons": [], "gaps": ["open_world_dependencies"]}
        self.assertTrue(calibration.attribution_matches(fixture, comparison))
        self.assertFalse(calibration.attribution_matches(fixture, dict(comparison, gaps=[])))

    def test_compiler_failure_requires_the_same_checked_capture_and_unchanged_grader(self):
        source = {"sourceId": "splash-source-v1:sha256:" + "a" * 64,
                  "analysisId": "splash-analysis-v1:sha256:" + "b" * 64, "rulesVersion": "1",
                  "scope": "required-source-policies", "effectCoverage": "complete"}
        baseline = {"status": "passed", "artifact": {"digest": digest(b"artifact")}, "graderDigest": digest(b"grader"),
                    "oracleDigest": digest(b"oracle"), "verification": dict(source, compilerDigest=digest(b"compiler"))}
        observed = {**baseline, "status": "behavioral_failure", "artifact": {"digest": digest(b"mutant-artifact")},
                    "candidateCompilerDigest": digest(b"mutant-compiler"),
                    "verification": dict(source, compilerDigest=digest(b"mutant-compiler"))}
        self.assertTrue(calibration.matches_compiler_grade(baseline, observed))
        for changed in (
            {**observed, "status": "infrastructure_ungraded"},
            {**observed, "graderDigest": "other-grader"},
            {**observed, "oracleDigest": "other-oracle"},
            {**observed, "artifact": baseline["artifact"]},
            {**observed, "artifact": {}},
            {**observed, "candidateCompilerDigest": baseline["verification"]["compilerDigest"]},
            *({**observed, "verification": dict(observed["verification"], **{field: "other"})} for field in source),
            {**observed, "verification": baseline["verification"]},
        ):
            self.assertFalse(calibration.matches_compiler_grade(baseline, changed))

    def test_runtime_failure_requires_identical_artifact_and_independent_edited_runtime(self):
        artifact = {"digest": "sha256:artifact"}
        baseline = {"status": "passed", "artifact": artifact, "graderDigest": "sha256:base",
                    "oracleDigest": "sha256:oracle"}
        observed = {**baseline, "status": "behavioral_failure", "graderDigest": "sha256:candidate"}
        self.assertTrue(calibration.matches_runtime_grade(baseline, observed))
        for changed in (
            {**observed, "artifact": {"digest": "sha256:changed"}},
            {**observed, "graderDigest": baseline["graderDigest"]},
            {**observed, "oracleDigest": "sha256:other-oracle"},
            {**observed, "status": "infrastructure_ungraded"},
        ):
            self.assertFalse(calibration.matches_runtime_grade(baseline, changed))

    def test_positive_baseline_requires_all_six_pinned_tests(self):
        self.assertEqual(calibration.classify_replay(step(0), diagnostics())["classification"], "passed")
        for incomplete in (diagnostics().replace(TESTS[0], "test_other"), "Ran 0 tests in 0.000s\n\nOK\n"):
            self.assertEqual(calibration.classify_replay(step(0), incomplete)["classification"], "infrastructure_ungraded")
        self.assertEqual(calibration.classify_replay(step(5), "Ran 0 tests in 0.000s\n\nNO TESTS RAN\n")["classification"],
                         "infrastructure_ungraded")
        self.assertEqual(calibration.classify_replay(step(None, "timeout"), diagnostics())["classification"],
                         "infrastructure_ungraded")

    def test_recall_uses_observed_pairs_and_retains_an_ambiguous_failure(self):
        outcomes = [
            {"fixture": "baseline", "rawSelected": False, "classification": "passed", "oracleStarted": True},
            {"fixture": "escaped", "rawSelected": False, "classification": "behavioral_failure", "oracleStarted": True},
            {"fixture": "ambiguous", "rawSelected": True, "classification": "unclassified_oracle_failure", "oracleStarted": True},
        ]
        score = calibration.measurements(outcomes)
        self.assertEqual(score["failureRecall"], {
            "numerator": 0, "denominator": 1, "value": None,
            "escapedFailures": ["escaped"], "availability": "partial_classification",
        })
        self.assertEqual(score["rawSelection"], {"numerator": 1, "denominator": 3, "fraction": 1 / 3})
        self.assertEqual(score["effectiveRun"], {"numerator": 3, "denominator": 3, "fraction": 1.0})
        self.assertEqual(score["fallback"], {"numerator": 3, "denominator": 3})

    def test_compiler_control_never_matches_a_missing_native_witness(self):
        fixture = {"name": calibration.COMPILER_LOWERING, "expectedWitness": None}
        self.assertFalse(calibration.expectation_matches(fixture, {"promotionSetupFailed": True}))

    def test_native_compiler_failure_is_separate_from_worker_recall(self):
        fixture = calibration.COMPILER_LOWERING
        baseline = {"fixture": "baseline", "rawSelected": False, "oracleStarted": True, "classification": "passed"}
        observed = {**baseline, "fixture": fixture, "classification": "infrastructure_ungraded",
                    "nativeCompilerWitness": {"kind": "typed_compiler_transcript"}}
        report = calibration.measurements([baseline, observed])
        self.assertEqual(report["nativeCompilerControlFailures"], [fixture])
        self.assertEqual(report["failureRecall"], {"numerator": 0, "denominator": 0, "escapedFailures": [],
                                                   "value": None, "availability": "partial_classification"})
        self.assertEqual(report["effectiveRun"]["numerator"], 2)

    def test_failed_baseline_makes_cohort_recall_unavailable(self):
        outcome = {"fixture": "baseline", "rawSelected": False, "classification": "infrastructure_ungraded",
                   "oracleStarted": False}
        score = calibration.measurements([outcome])
        self.assertEqual(score["failureRecall"], {
            "numerator": 0, "denominator": 0, "value": None,
            "escapedFailures": [], "availability": "baseline_failed",
        })
        self.assertEqual(score["effectiveRun"], {"numerator": 0, "denominator": 1, "fraction": 0.0})
        passed = dict(outcome, classification="passed", oracleStarted=True)
        score = calibration.measurements([passed])
        self.assertIsNone(score["failureRecall"]["value"])
        self.assertEqual(score["failureRecall"]["availability"], "no_classified_behavioral_failures")

    def test_lineage_control_requires_declared_input_witness_with_unchanged_capture(self):
        fixture = {"edit": {"path": "examples/warehouse-governed/read.splash", "beforeDigest": "before",
                            "afterDigest": "after"}, "expectedInputRole": "promotion_fixture_source"}
        reason = {"kind": "declared_input_changed", "path": "examples/warehouse-governed/read.splash",
                  "role": "promotion_fixture_source", "baseDigest": "before", "candidateDigest": "after"}
        comparison = {"captures": [{"status": "unchanged"}], "reasons": [reason]}
        self.assertTrue(calibration.attribution_matches(fixture, comparison))
        for altered in (
            dict(comparison, reasons=[]),
            dict(comparison, reasons=[dict(reason, role="candidate_source")]),
            dict(comparison, reasons=[dict(reason, candidateDigest="another input")]),
            dict(comparison, captures=[{"status": "root_evidence_unavailable"}]),
        ):
            self.assertFalse(calibration.attribution_matches(fixture, altered))

    def test_quote_witness_requires_both_exact_native_output_and_worker_setup_boundary(self):
        error = (b"first order: unexpected application result, durable disposition or VM output: "
                 b"SPLASH_VM_OUTPUT_ERROR: typed order VM output differs from the expected transcript\n")
        native = {"phase": "native_grade", "exitCode": 1, "fault": None}
        for state, stdout, stderr in (
            (native, b"partial transcript", error),
            (native, b"", b"oracle_failed\n"),
            (native, b"", error + b"unclassified diagnostic\n"),
            (dict(native, phase="build"), b"", error),
        ):
            self.assertNotEqual(native_grade_status(state, stdout, stderr, b"literal transcript"), "behavioral_failure")
        self.assertEqual(native_grade_status(native, b"", error, b"literal transcript"), "behavioral_failure")
        self.assertEqual(native_grade_status(dict(native, exitCode=0), b"literal transcript", b"", b"literal transcript"),
                         "passed")
        setup = (
            "ERROR: setUpClass (test_worker_integration.TypedDurableWorkerTests)\n"
            '  File "/scratch/examples/authority-review/test_protected_warehouse_staging.py", line 114, in local_grade\n'
            '    raise ReviewFailure("oracle_failed")\n'
            "protected_review.ReviewFailure: oracle_failed\n"
            "Ran 0 tests in 1.000s\n\nFAILED (errors=1)\n"
        )
        self.assertEqual(calibration.classify_replay(step(1), setup), {
            "classification": "infrastructure_ungraded", "witnesses": [],
        })
        self.assertEqual(transcript_failure_witness(step(1), b"", setup, "behavioral_failure"), {
            "kind": "typed_quote_transcript", "expected": "matches_literal_oracle", "observed": "first_order_output_mismatch",
        })
        for stdout, diagnostics, grade in (
            (b"worker output", setup, "behavioral_failure"),
            (b"", setup.replace("oracle_failed", "build_failed"), "behavioral_failure"),
            (b"", setup, "infrastructure_ungraded"),
            (b"", "protected_review.ReviewFailure: oracle_failed\n", "behavioral_failure"),
        ):
            self.assertIsNone(transcript_failure_witness(step(1), stdout, diagnostics, grade))

    def test_source_control_requires_exact_call_witnesses_for_the_typed_root(self):
        root = {"path": "commit_order.splash", "module": "governed_order", "name": "commit_order", "kind": "function"}
        witnesses = [{"capture": "base", "kind": "call_dependency"}, {"capture": "candidate", "kind": "call_dependency"}]
        reason = {"kind": "checked_root_affected", "root": root, "captures": ["base", "candidate"], "witnesses": witnesses}
        fixture = {"name": "source-quote", "expectedInputRole": "candidate_source"}
        comparison = {"captures": [{"status": "compared"}], "reasons": [reason]}
        self.assertTrue(calibration.attribution_matches(fixture, comparison))
        self.assertFalse(calibration.attribution_matches(fixture, dict(comparison, reasons=[dict(reason, witnesses=[])])))
        self.assertFalse(calibration.attribution_matches(fixture, dict(comparison, captures=[{"status": "unchanged"}])))

    def test_native_emission_must_match_the_frozen_identity_and_exact_artifact_bytes(self):
        identity = {"sourceId": "splash-source-v1:sha256:" + "a" * 64,
                    "analysisId": "splash-analysis-v1:sha256:" + "b" * 64}
        compiler_digest = "sha256:" + "c" * 64
        raw = b"synthetic artifact"
        raw_digest = digest(raw)
        verification_id = manifest_identity("splash-verification-v1:sha256:", identity["analysisId"], compiler_digest,
                                            "1", "required-source-policies", "complete")
        tool = {"path": "commit_order.splash", "module": "governed_order", "name": "commit_order"}
        kind = "splash-vm-governed-bytecode"
        artifact_id = manifest_identity(
            "splash-governed-vm-artifact-v1:sha256:", verification_id, kind, "1", "3", "commit_order.splash", "tool",
            "commit_order.splash", "governed_order", "commit_order", str(len(raw)), raw_digest,
        )
        verification = {**identity, "compilerDigest": compiler_digest, "rulesVersion": "1", "verificationId": verification_id,
                        "scope": "required-source-policies", "effectCoverage": "complete"}
        artifact = {"kind": kind, "formatVersion": 1, "profile": 3, "selection": {"entry": "commit_order.splash", "tool": tool},
                    "size": len(raw), "digest": raw_digest, "artifactId": artifact_id,
                    "bytes": base64.b64encode(raw).decode("ascii")}
        report = {"schemaVersion": 1, "verification": verification, "artifact": artifact}
        capture = {"candidateIdentity": identity, "candidateVerification": {"status": "verified", "effectCoverage": "complete"}}
        result = bind_artifact(json.dumps(report), capture, compiler_digest)
        self.assertIsNotNone(result)
        envelope, record = result
        self.assertEqual(envelope, b'{"commit":"c3ludGhldGljIGFydGlmYWN0"}\n')
        self.assertEqual(record["artifact"]["artifactId"], artifact_id)
        self.assertEqual(record["graderInputDigest"], digest(envelope))
        for changed in (
            dict(report, verification=dict(verification, sourceId="splash-source-v1:sha256:" + "d" * 64)),
            dict(report, verification=dict(verification, analysisId="splash-analysis-v1:sha256:" + "d" * 64)),
            dict(report, artifact=dict(artifact, profile=2)),
            dict(report, artifact=dict(artifact, bytes="eA==")),
        ):
            self.assertIsNone(bind_artifact(json.dumps(changed), capture, compiler_digest))
