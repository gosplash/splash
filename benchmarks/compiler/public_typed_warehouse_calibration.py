"""Calibrate the typed Warehouse shadow proposal against its full local replay."""

import argparse
import json
from pathlib import Path
import re
import shutil
import stat
import subprocess
import sys
import tarfile
import tempfile

from public_shadow_experiment import HARNESS_FILES, save_json, snapshot_digest, stage_revision
from public_test_attribution import ROOT, WAREHOUSE_HOST, digest
from public_test_shadow import proposal_for_lane, require_exact_root_capability
from public_typed_warehouse_grading import (
    ORACLE, SOURCE_QUOTE, TOOL, build_compiler, build_grader, grade_capture, grade_compiler_control, grade_runtime_control,
    matches_compiler_grade, matches_runtime_grade, promotion_setup_failed, read_log, transcript_failure_witness,
)
from public_typed_warehouse_shadow import ADAPTER, ARCHIVE_PATHS, TEST_ID, WORKER, run_typed_command, typed_lane


MANIFEST = Path(__file__).with_name("public_typed_warehouse_fixtures.json")
REFERENCE_PATHS = {
    "baseline": None,
    "promotion-lineage": f"{WAREHOUSE_HOST}/read.splash",
    "receipt-presentation": f"{WORKER}/typed_order.go",
    SOURCE_QUOTE: f"{WAREHOUSE_HOST}/fulfillment.splash",
}
RUNTIME_PRINT = "unmodeled-runtime-print"
COMPILER_LOWERING = "unmodeled-compiler-lowering"
EXPANDED_PATHS = {**REFERENCE_PATHS, "sqlite-stock": ADAPTER, RUNTIME_PRINT: "internal/vm/vm.go"}
COMPILER_PATHS = {**EXPANDED_PATHS, COMPILER_LOWERING: "internal/compiler/internal/lowering/vm.go"}
COHORT_PATHS = {"reference": REFERENCE_PATHS, "expanded": EXPANDED_PATHS, "compiler": COMPILER_PATHS}
HARNESS = (*HARNESS_FILES, "public_typed_warehouse_shadow.py", "public_typed_warehouse_grading.py", Path(__file__).name)

TEST_METHODS = {
    "test_distinct_orders_and_stock_rejection_share_admitted_artifact",
    "test_two_workers_and_restart_commit_once",
    "test_worker_loses_reply_after_commit",
    "test_worker_loses_reply_before_commit",
    "test_wrong_order_issued_target_and_grant_never_reach_store",
    "test_wrong_pin_never_reaches_adapter",
}
QUALIFIED_TEST = r"(?P<test>test_\w+) \(test_worker_integration\.TypedDurableWorkerTests(?:\.(?P=test))?\)"
TEST_ROW = re.compile(rf"(?m)^{QUALIFIED_TEST} \.\.\. (ok|FAIL)$")
FAILURE_BLOCK = re.compile(rf"(?ms)^FAIL: {QUALIFIED_TEST}\n-{{20,}}\n(.*?)(?=^={{20,}}\n|^-{{20,}}\nRan |\Z)")
RECEIPT_ASSERTION = re.compile(
    r'(?m)^  File "[^\n]+/test_worker_integration\.py", line \d+, in assert_committed\n'
    r'    self\.assertEqual\(json\.loads\(stdout\), \{\n(?: +[^\n]*\n)*AssertionError:'
)
RECEIPT_DIFF = re.compile(r"- +'receipt': \{'id': (-?\d+),\n\+ +'receipt': \{'id': (\d+),")
STOCK_TEST = "test_distinct_orders_and_stock_rejection_share_admitted_artifact"
STOCK_ASSERTION = re.compile(
    rf'(?m)^  File "[^\n]+/test_worker_integration\.py", line \d+, in {STOCK_TEST}\n'
    r'    self\.assertEqual\(self\.read_database\(\)\[0\], \{1412: 4, 2307: 5\}\)\n'
    r'(?: +[^\n]*\n)*AssertionError: \{1412: 4, 2307: (\d+)\} != \{1412: 4, 2307: 5\}$'
)


def literal_worker_failure(test, block):
    diff = "\n".join(re.findall(r"(?m)^[+-].+$", block))
    stock = STOCK_ASSERTION.search(block) if test == STOCK_TEST else None
    if stock and stock[1] != "5" and diff == f"- {{1412: 4, 2307: {stock[1]}}}\n+ {{1412: 4, 2307: 5}}":
        return {"test": test, "kind": "persisted_stock_2307", "expected": 5, "observed": int(stock[1])}
    receipt = RECEIPT_DIFF.fullmatch(diff)
    if RECEIPT_ASSERTION.search(block) and receipt and receipt[2] == "1" and receipt[1] != receipt[2]:
        return {"test": test, "kind": "committed_receipt_id", "expected": 1, "observed": int(receipt[1])}
    return None


def classify_replay(step, diagnostics):
    classification = "infrastructure_ungraded"
    code = step["exitCode"]
    if step["fault"] is not None or step["phase"] != "oracle" or re.search(r"(?m)^Ran 0 tests in ", diagnostics):
        return {"classification": classification, "witnesses": []}

    rows = TEST_ROW.findall(diagnostics)
    full_suite = (len(rows) == len(TEST_METHODS) and {test for test, _ in rows} == TEST_METHODS
                  and re.search(r"(?m)^Ran 6 tests in ", diagnostics))
    failed = {test for test, status in rows if status == "FAIL"}
    if code == 0 and full_suite and not failed and re.search(r"(?m)^OK$", diagnostics):
        return {"classification": "passed", "witnesses": []}
    if code != 1:
        return {"classification": classification, "witnesses": []}

    classification = "unclassified_oracle_failure"
    summary = re.search(r"(?m)^FAILED \(failures=(\d+)\)$", diagnostics)
    blocks = FAILURE_BLOCK.findall(diagnostics)
    if (not full_suite or not failed or summary is None or int(summary[1]) != len(failed)
            or len(blocks) != len(failed) or {test for test, _ in blocks} != failed):
        return {"classification": classification, "witnesses": []}

    witnesses = []
    for test, block in blocks:
        witness = literal_worker_failure(test, block)
        if witness is None:
            return {"classification": classification, "witnesses": []}
        witnesses.append(witness)
    return {"classification": "behavioral_failure", "witnesses": witnesses}


def measurements(outcomes):
    baseline_failed = outcomes[0]["classification"] != "passed"
    failures = [row for row in outcomes[1:] if row["classification"] == "behavioral_failure"]
    escaped = [row["fixture"] for row in failures if not row["rawSelected"]]
    selected = len(failures) - len(escaped)
    if baseline_failed:
        availability = "baseline_failed"
    elif any(row["classification"] in ("infrastructure_ungraded", "unclassified_oracle_failure") for row in outcomes):
        availability = "partial_classification"
    else:
        availability = "available" if failures else "no_classified_behavioral_failures"
    raw = sum(row["rawSelected"] for row in outcomes)
    ran = sum(row["oracleStarted"] for row in outcomes)
    eligible = len(outcomes)
    report = {
        "failureRecall": {
            "numerator": selected, "denominator": len(failures), "escapedFailures": escaped,
            "value": selected / len(failures) if availability == "available" else None,
            "availability": availability,
        },
        "rawSelection": {"numerator": raw, "denominator": eligible, "fraction": raw / eligible},
        "effectiveRun": {"numerator": ran, "denominator": eligible, "fraction": ran / eligible},
        "fallback": {"numerator": eligible, "denominator": eligible},
        "notRun": sum(row["classification"] == "not_run" for row in outcomes),
        "nativeGradeStarts": sum(
            "gradeStep" in row.get("nativeGrading", {}) and row["nativeGrading"]["gradeStep"]["fault"] != "spawn_error"
            for row in outcomes
        ),
    }
    compiler_controls = [row["fixture"] for row in outcomes if "nativeCompilerWitness" in row]
    if any(row["fixture"] == COMPILER_LOWERING for row in outcomes):
        report["nativeCompilerControlFailures"] = compiler_controls
    return report


def read_manifest(data):
    manifest = json.loads(data)
    fixtures = manifest["fixtures"]
    paths = {1: REFERENCE_PATHS, 2: EXPANDED_PATHS, 3: COMPILER_PATHS}.get(manifest["schemaVersion"])
    if paths is None or [fixture["name"] for fixture in fixtures] != list(paths):
        raise ValueError("invalid typed calibration fixture manifest")
    for fixture in fixtures:
        edit = fixture["edit"]
        if (None if edit is None else edit["path"]) != paths[fixture["name"]]:
            raise ValueError(f"{fixture['name']}: edit does not match its fixed public input")
    return manifest


def apply_edit(directory, fixture):
    edit = fixture["edit"]
    if edit is None:
        return
    path = directory / edit["path"]
    before = path.read_bytes()
    find, replace = (edit[key].encode("utf-8") for key in ("find", "replace"))
    if digest(before) != edit["beforeDigest"] or before.count(find) != 1:
        raise ValueError(f"{fixture['name']}: baseline input does not match the fixture pin")
    after = before.replace(find, replace, 1)
    if digest(after) != edit["afterDigest"]:
        raise ValueError(f"{fixture['name']}: edited input does not match the fixture pin")
    path.write_bytes(after)


def harness_identity(manifest_bytes):
    return {
        "fixtureManifestDigest": digest(manifest_bytes),
        "harnessDigests": {name: digest(Path(__file__).with_name(name).read_bytes()) for name in HARNESS},
    }


def attribution_matches(fixture, comparison):
    if fixture.get("name") == SOURCE_QUOTE:
        return ([capture["status"] for capture in comparison["captures"]] == ["compared"]
                and comparison["reasons"] == [{
                    "kind": "checked_root_affected", "root": {**TOOL, "kind": "function"},
                    "captures": ["base", "candidate"],
                    "witnesses": [{"capture": side, "kind": "call_dependency"} for side in ("base", "candidate")],
                }])
    if [capture["status"] for capture in comparison["captures"]] != ["unchanged"]:
        return False
    if fixture.get("name") in (RUNTIME_PRINT, COMPILER_LOWERING):
        return not comparison["reasons"] and comparison["gaps"] == ["open_world_dependencies"]
    edit = fixture["edit"]
    if edit is None:
        return not comparison["reasons"]
    return comparison["reasons"] == [{
        "kind": "declared_input_changed", "path": edit["path"], "role": fixture["expectedInputRole"],
        "baseDigest": edit["beforeDigest"], "candidateDigest": edit["afterDigest"],
    }]


def expectation_matches(fixture, outcome):
    expected = fixture["expectedWitness"]
    if fixture["name"] == COMPILER_LOWERING:
        return (expected is not None and outcome.get("nativeCompilerWitness") == expected
                and outcome.get("promotionSetupFailed") is True)
    if expected is None:
        return outcome["classification"] == "passed"
    return outcome["classification"] == "behavioral_failure" and bool(outcome["witnesses"]) and all(
        {key: witness[key] for key in ("kind", "expected", "observed")} == expected
        for witness in outcome["witnesses"]
    )


def run_calibration(repo, compiler, output, *, manifest_path=MANIFEST, cohort="expanded"):
    repo, compiler, output = repo.resolve(), compiler.resolve(), output.resolve()
    if output.is_relative_to(repo) or output.exists():
        raise ValueError("--output must be a new evidence directory outside the checkout")
    data = manifest_path.read_bytes()
    manifest = read_manifest(data)
    identity = harness_identity(data)
    fixtures = manifest["fixtures"]
    if cohort == "compiler" and len(fixtures) != len(COMPILER_PATHS):
        raise ValueError("the compiler cohort requires a compiler-control manifest")
    fixtures = fixtures[:len(COHORT_PATHS[cohort])]
    names = {fixture["name"] for fixture in fixtures}
    cohort_name = "compiler" if COMPILER_LOWERING in names else "expanded" if RUNTIME_PRINT in names else "reference"
    revision = manifest["baselineCommit"]
    with tempfile.TemporaryDirectory(prefix="splash-typed-calibration-") as temp:
        work = Path(temp).resolve()
        base = work / "baseline"
        stage_revision(repo, revision, base, ARCHIVE_PATHS, "baselineCommit")
        trusted_compiler = work / ("splash" + compiler.suffix)
        shutil.copyfile(compiler, trusted_compiler)
        trusted_compiler.chmod(stat.S_IRUSR | stat.S_IXUSR)
        compiler_digest = digest(trusted_compiler.read_bytes())
        require_exact_root_capability(trusted_compiler, work / "exact-root-capability")
        base_snapshot = snapshot_digest(base)
        left = typed_lane(base, trusted_compiler, work / "baseline-closure")
        recipe, = left["commands"]
        proposals = {}
        for fixture in fixtures:
            name = fixture["name"]
            candidate = work / name
            if fixture["edit"] is None:
                snapshot, right = base_snapshot, left
            else:
                shutil.copytree(base, candidate)
                apply_edit(candidate, fixture)
                snapshot = snapshot_digest(candidate)
                right = typed_lane(candidate, trusted_compiler, work / f"{name}-closure")
            comparison = proposal_for_lane(base, candidate, trusted_compiler, left, right, 100, "exact")
            if snapshot_digest(candidate) != snapshot or digest(trusted_compiler.read_bytes()) != compiler_digest:
                raise ValueError(f"{name}: staged inputs changed during attribution")
            proposals[name] = {
                "snapshotDigest": snapshot, "comparison": comparison, "rawSelected": bool(comparison["reasons"]),
                "fallback": {"required": True, "causes": comparison["gaps"]},
                "attributionExpectationMatches": attribution_matches(fixture, comparison),
            }
        if snapshot_digest(base) != base_snapshot or harness_identity(manifest_path.read_bytes()) != identity:
            raise ValueError("baseline or calibration inputs changed during attribution")

        output.mkdir(parents=True)
        proposal_file = output / "proposals.json"
        protocol = {
            "testId": TEST_ID, "cohort": cohort_name,
            "baselineCommit": revision, "publicArchivePaths": list(ARCHIVE_PATHS),
            "inspectionCompilerDigest": compiler_digest, "rootEvidence": "exact", "impactLimit": 100,
            "requiresFullSuite": True, "requiresReplay": True, "evidenceReuse": "unsupported",
            "nativeGrade": {
                "fixtures": [name for name in ("baseline", SOURCE_QUOTE, RUNTIME_PRINT, COMPILER_LOWERING) if name in names],
                "graderFromFixture": [RUNTIME_PRINT] if RUNTIME_PRINT in names else [],
                "oracle": ORACLE, "tool": TOOL, "profile": 3,
            },
            **identity,
        }
        if COMPILER_LOWERING in names:
            protocol["nativeGrade"]["compilerFromFixture"] = ["baseline", COMPILER_LOWERING]
        save_json(proposal_file, {"schemaVersion": 1, "mode": "typed_warehouse_calibration", "protocol": protocol,
                                  "recipe": recipe, "fixtures": proposals})
        proposal_digest = digest(proposal_file.read_bytes())
        outcomes = []
        grader = work / ("native-grader" + compiler.suffix)
        grader_digest = None
        replay_compiler, replay_digest = trusted_compiler, compiler_digest
        transcript = b""
        for fixture in fixtures:
            name = fixture["name"]
            candidate = work / name
            proposal = proposals[name]
            outcome = {
                "fixture": name, "rawSelected": proposal["rawSelected"], "snapshotDigest": proposal["snapshotDigest"],
                "attributionExpectationMatches": proposal["attributionExpectationMatches"],
            }
            if outcomes and outcomes[0]["classification"] != "passed":
                outcome.update(classification="not_run", reason="baseline_failed", oracleStarted=False,
                               replayExpectationMatches=None)
            else:
                check_replay_inputs(candidate, proposal, trusted_compiler, compiler_digest, proposal_file, proposal_digest)
                step, diagnostics = run_typed_command(recipe, candidate, output, name)
                check_replay_inputs(candidate, proposal, trusted_compiler, compiler_digest, proposal_file, proposal_digest)
                worker = classify_replay(step, diagnostics)
                ran = re.search(r"(?m)^Ran (\d+) tests? in ", diagnostics)
                outcome.update(step=step, oracleStarted=step["fault"] != "spawn_error", **worker)
                outcome["workerReplay"] = {**worker, "testsRun": int(ran[1]) if ran else None}
                captures = proposal["comparison"]["captures"]
                if name == "baseline" and worker["classification"] == "passed":
                    build = build_grader(base, grader, output)
                    outcome["nativeGraderBuild"] = build
                    if build["fault"] is None and build["exitCode"] == 0 and grader.is_file():
                        grader_digest = digest(grader.read_bytes())
                        transcript = (base / ORACLE).read_bytes()
                        if COMPILER_LOWERING in names:
                            replay_compiler = work / ("baseline-compiler" + compiler.suffix)
                            compiler_build = build_compiler(base, replay_compiler, output)
                            outcome["nativeCompilerBuild"] = compiler_build
                            if (compiler_build["fault"] is None and compiler_build["exitCode"] == 0
                                    and replay_compiler.is_file()):
                                replay_digest = digest(replay_compiler.read_bytes())
                            else:
                                replay_digest = None
                        outcome["nativeGrading"] = (
                            grade_capture(replay_compiler, replay_digest, grader, grader_digest, transcript,
                                          candidate, captures, output, work)
                            if replay_digest is not None else
                            {"status": "infrastructure_ungraded", "reason": "baseline_compiler_build_failed"}
                        )
                    else:
                        outcome["nativeGrading"] = {"status": "infrastructure_ungraded", "reason": "native_grader_build_failed"}
                    if outcome["nativeGrading"]["status"] != "passed":
                        outcome["classification"] = "infrastructure_ungraded"
                elif name == COMPILER_LOWERING:
                    grade = grade_compiler_control(replay_compiler, replay_digest, grader, grader_digest, transcript,
                                                   candidate, captures, output, work)
                    outcome["nativeGrading"] = grade
                    outcome["promotionSetupFailed"] = promotion_setup_failed(
                        step, read_log(step, output, "stdout"), diagnostics,
                    )
                    # The worker records only a generic setup error. The matched
                    # native replay has its own independently observed failure.
                    if matches_compiler_grade(outcomes[0]["nativeGrading"], grade):
                        outcome["nativeCompilerWitness"] = {
                            "kind": "typed_compiler_transcript", "expected": "matches_literal_oracle",
                            "observed": "first_order_output_mismatch",
                        }
                elif name in (SOURCE_QUOTE, RUNTIME_PRINT):
                    if name == RUNTIME_PRINT:
                        grade = grade_runtime_control(replay_compiler, replay_digest, compiler.suffix, transcript,
                                                      candidate, captures, output, work)
                        grade_status = grade["status"] if matches_runtime_grade(outcomes[0]["nativeGrading"], grade) else None
                        kind = "typed_runtime_transcript"
                    else:
                        grade = grade_capture(replay_compiler, replay_digest, grader, grader_digest, transcript,
                                              candidate, captures, output, work)
                        grade_status, kind = grade["status"], "typed_quote_transcript"
                    outcome["nativeGrading"] = grade
                    witness = transcript_failure_witness(step, read_log(step, output, "stdout"), diagnostics,
                                                         grade_status, kind=kind)
                    if witness is not None:
                        outcome.update(classification="behavioral_failure", witnesses=[witness])
                    elif worker["classification"] != "infrastructure_ungraded":
                        outcome.update(classification="unclassified_oracle_failure", witnesses=[])
                check_replay_inputs(candidate, proposal, trusted_compiler, compiler_digest, proposal_file, proposal_digest)
                outcome["replayExpectationMatches"] = expectation_matches(fixture, outcome)
            outcomes.append(outcome)
        if harness_identity(manifest_path.read_bytes()) != identity:
            raise ValueError("calibration inputs changed during replay")
        report = {"schemaVersion": 1, "mode": "typed_warehouse_calibration", "protocol": protocol,
                  "proposalDigest": proposal_digest, "measurements": measurements(outcomes), "outcomes": outcomes}
        save_json(output / "outcomes.json", report)
        return report


def check_replay_inputs(candidate, proposal, compiler, compiler_digest, proposal_file, proposal_digest):
    if (snapshot_digest(candidate) != proposal["snapshotDigest"] or digest(compiler.read_bytes()) != compiler_digest
            or digest(proposal_file.read_bytes()) != proposal_digest):
        raise ValueError(f"{candidate.name}: staged inputs, inspection compiler or proposal changed around replay")


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--splash", type=Path, required=True, help="trusted built compiler with exact impact root support")
    parser.add_argument("--output", type=Path, required=True, help="new evidence directory outside the checkout")
    parser.add_argument("--cohort", choices=tuple(COHORT_PATHS), default="expanded",
                        help="replay the original four, expanded six or compiler seven fixtures")
    args = parser.parse_args(argv)
    try:
        report = run_calibration(ROOT, args.splash, args.output, cohort=args.cohort)
    except (OSError, RuntimeError, ValueError, subprocess.SubprocessError, tarfile.TarError) as error:
        parser.exit(2, f"typed Warehouse calibration: {error}\n")
    print(json.dumps(report["measurements"], indent=2, sort_keys=True))
    return int(any(not (row["attributionExpectationMatches"] and row["replayExpectationMatches"])
                   for row in report["outcomes"]))


if __name__ == "__main__":
    sys.exit(main())
