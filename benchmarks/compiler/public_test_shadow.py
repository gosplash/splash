"""Propose affected public test commands without reading any test outcomes."""

import base64
from pathlib import Path, PurePosixPath
import tempfile
import time

from public_test_attribution import (
    INVOICE_GRADER, canonical_identity, compiler_report, digest, build_report,
)

TEST_IDS = (
    "invoice.splash-vm.reference",
    "invoice.splash-go.reference",
    "warehouse.vm2.oracle",
    "warehouse.governed.oracle",
)


def index_tests(report):
    tests = report["tests"]
    if tuple(test["testId"] for test in tests) != TEST_IDS:
        raise ValueError("unsupported public attribution command universe")
    return {test["testId"]: test for test in tests}


def local_path(value):
    path = PurePosixPath(value)
    if not value or value != path.as_posix() or path.is_absolute() or not path.parts or ".." in path.parts or "\\" in value:
        raise ValueError("invalid staged source path")
    return path


def stage_capture(destination, repo, test, capture):
    declared = {row["path"]: row for row in test["inputs"]}
    generated = {row["path"]: row for row in test["generatedInputs"]}
    seen = set()
    destination.mkdir()
    for source in capture["stagedInputs"]:
        name = source["path"]
        local_path(name)
        if name in seen:
            raise ValueError("duplicate staged source path")
        seen.add(name)
        if source.get("generated") is True:
            evidence = generated[name]
            if evidence.get("encoding") != "base64":
                raise ValueError("unsupported generated source encoding")
            data = base64.b64decode(evidence["data"], validate=True)
        else:
            repo_path = source["repoPath"]
            evidence = declared[repo_path]
            if evidence["role"] != "candidate_source" or evidence["status"] != "available":
                raise ValueError("staged source lacks a declared candidate input")
            path = repo / local_path(repo_path)
            if path.resolve(strict=True) != path or not path.is_file():
                raise ValueError("staged input has an unsupported locator")
            data = path.read_bytes()
        if digest(data) != evidence["digest"]:
            raise ValueError("staged source digest changed")
        target = destination / name
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_bytes(data)
    entry = capture["entry"]
    if entry not in seen:
        raise ValueError("entry is absent from staged source")
    return destination / entry


def verified_root(capture):
    root = capture["root"]
    identity = canonical_identity(capture)
    declaration = root.get("declaration")
    if (
        capture["sourceVerification"]["status"] != "verified" or root["status"] != "matched"
        or identity is None or not isinstance(declaration, dict)
        or declaration.get("path") != capture["entry"]
        or f"{declaration.get('module')}.{declaration.get('name')}" != root["selector"]
    ):
        return None
    return {**declaration, "kind": "function"}


def compare_capture(compiler, base_repo, candidate_repo, base_test, candidate_test, base, candidate, limit):
    evidence = {
        "entry": candidate["entry"], "selector": candidate["root"]["selector"],
        "baseIdentity": base["identity"], "candidateIdentity": candidate["identity"],
        "baseVerification": base["sourceVerification"], "candidateVerification": candidate["sourceVerification"],
        "baseRoot": base["root"], "candidateRoot": candidate["root"],
    }
    before_root, after_root = verified_root(base), verified_root(candidate)
    if before_root is None or after_root is None or before_root != after_root:
        return {**evidence, "status": "root_evidence_unavailable"}, [], ["unverified_or_mismatched_root"]
    evidence["root"] = after_root
    if base["identity"] == candidate["identity"]:
        return {**evidence, "status": "unchanged"}, [], []

    start = time.perf_counter_ns()
    with tempfile.TemporaryDirectory(prefix="splash-shadow-impact-") as temp:
        directory = Path(temp)
        try:
            before = stage_capture(directory / "base", base_repo, base_test, base)
            after = stage_capture(directory / "candidate", candidate_repo, candidate_test, candidate)
        except (KeyError, OSError, RuntimeError, ValueError):
            return {**evidence, "status": "reconstruction_failed"}, [], ["unsupported_source_staging"]
        rc, comparison = compiler_report(
            compiler, directory, ["impact", str(before), str(after), "--json", "--limit", str(limit)],
        )
    evidence["impactElapsedNs"] = time.perf_counter_ns() - start
    if rc != 0 or comparison is None or not isinstance(comparison.get("result"), dict):
        return {**evidence, "status": "impact_unavailable"}, [], ["impact_unavailable"]
    for side, capture in (("base", base), ("candidate", candidate)):
        reported = comparison.get(side, {})
        if (
            not isinstance(reported, dict) or canonical_identity(reported) != capture["identity"]
            or reported.get("verdict") != capture["sourceVerification"]["status"]
        ):
            return {**evidence, "status": "capture_identity_mismatch"}, [], ["impact_capture_identity_mismatch"]
    result = comparison["result"]
    coverage, projection, affected = (result.get(field) for field in ("coverage", "projection", "affected"))
    if not isinstance(coverage, dict) or not isinstance(projection, dict) or not isinstance(affected, list):
        return {**evidence, "status": "impact_unavailable"}, [], ["unsupported_impact_result"]
    evidence.update(status="compared", coverage=coverage, projection=projection)
    gaps = []
    if coverage.get("complete") is not True:
        gaps.append("impact_coverage_incomplete")
    if projection.get("truncated") is not False:
        gaps.append("impact_projection_truncated")
    reasons = []
    checked_kinds = {"declaration_changed", "call_dependency", "type_dependency", "function_reference"}
    for row in affected:
        if row["declaration"] != after_root:
            continue
        witnesses = {
            (reason["capture"], reason["kind"]) for reason in row["reasons"]
            if reason.get("capture") in ("base", "candidate") and reason.get("kind") in checked_kinds
        }
        if witnesses:
            sides = [side for side in ("base", "candidate") if any(capture == side for capture, _ in witnesses)]
            reasons.append({"kind": "checked_root_affected", "root": after_root, "captures": sides,
                            "witnesses": [{"capture": capture, "kind": kind}
                                          for capture, kind in sorted(witnesses)]})
        elif row["reasons"]:
            gaps.append("impact_root_only_coverage_widening")
        else:
            gaps.append("impact_root_witness_unavailable")
        break
    return evidence, reasons, gaps


def proposal_for_lane(base_repo, candidate_repo, compiler, left, right, limit):
    test_id = left["testId"]
    result = {"testId": test_id, "reasons": [], "gaps": [], "captures": []}
    reasons, gaps = result["reasons"], result["gaps"]
    if left["dependencies"]["completeness"] != "complete" or right["dependencies"]["completeness"] != "complete":
        gaps.append("open_world_dependencies")
    if left["commands"] != right["commands"] or left["compilerRole"] != right["compilerRole"]:
        gaps.append("command_attribution_mismatch")
    old = {item["path"]: item for item in left["inputs"]}
    new = {item["path"]: item for item in right["inputs"]}
    for path in sorted(old.keys() | new.keys()):
        before, after = old.get(path, {}), new.get(path, {})
        if before.get("role") != after.get("role"):
            gaps.append("declared_input_role_mismatch")
            continue
        if before.get("status") != "available" or after.get("status") != "available":
            gaps.append("declared_input_unavailable")
            continue
        role = after["role"]
        if before["digest"] != after["digest"] and role != "candidate_source":
            reasons.append({"kind": "declared_input_changed", "path": path, "role": role,
                            "baseDigest": before["digest"], "candidateDigest": after["digest"]})
    old_generated = {item["path"]: item["digest"] for item in left["generatedInputs"]}
    new_generated = {item["path"]: item["digest"] for item in right["generatedInputs"]}
    for path in sorted(old_generated.keys() | new_generated.keys()):
        if path not in old_generated or path not in new_generated:
            gaps.append("generated_input_unavailable")
        elif old_generated[path] != new_generated[path]:
            reasons.append({"kind": "generated_input_changed", "path": path,
                            "baseDigest": old_generated[path], "candidateDigest": new_generated[path]})

    def capture_key(capture):
        return capture["entry"], capture["root"]["selector"], capture["root"]["invocationKind"]

    old_captures = {capture_key(capture): capture for capture in left["sourceCaptures"]}
    new_captures = {capture_key(capture): capture for capture in right["sourceCaptures"]}
    if old_captures.keys() != new_captures.keys() or not old_captures:
        gaps.append("capture_set_mismatch")
    for key in sorted(old_captures.keys() & new_captures.keys()):
        evidence, known, missing = compare_capture(
            compiler, base_repo, candidate_repo, left, right, old_captures[key], new_captures[key], limit,
        )
        result["captures"].append(evidence)
        reasons.extend(known)
        gaps.extend(missing)
    result["gaps"] = sorted(set(gaps))
    return result


def propose(base_repo, candidate_repo, compiler, changed_paths, *, baseline=None, limit=100):
    """Compare trusted baseline and staged public inputs before running the suite."""
    if type(limit) is not int or not 1 <= limit <= 100:
        raise ValueError("impact limit must be between 1 and 100")
    base_repo, candidate_repo, compiler = base_repo.resolve(), candidate_repo.resolve(), compiler.resolve()
    start = time.perf_counter_ns()
    if baseline is None:
        baseline = build_report(base_repo, compiler)
    old = index_tests(baseline)
    trusted_grader = next(row for row in old[TEST_IDS[0]]["inputs"] if row["path"] == INVOICE_GRADER)
    if trusted_grader["status"] != "available":
        raise ValueError("trusted baseline Invoice grader is unavailable")
    attributed = build_report(candidate_repo, compiler, trusted_grader_digest=trusted_grader["digest"])
    new = index_tests(attributed)
    attribution_elapsed = time.perf_counter_ns() - start
    cases = []
    compiler_digest = digest(compiler.read_bytes())
    candidate_digest = attributed["inspectionCompiler"]["digest"]
    baseline_digest = baseline["inspectionCompiler"]["digest"]
    for test_id in TEST_IDS:
        report = proposal_for_lane(base_repo, candidate_repo, compiler, old[test_id], new[test_id], limit)
        if baseline_digest != candidate_digest or candidate_digest != compiler_digest:
            report["gaps"] = sorted(set(report["gaps"]) | {"compiler_measurement_mismatch"})
            if candidate_digest == compiler_digest and new[test_id]["compilerRole"] == "lane_compiler":
                report["reasons"].append({"kind": "lane_compiler_changed"})
        cases.append(report)
    declared = {row["path"] for tests in (old, new) for test in tests.values() for row in test["inputs"]}
    changed_paths = sorted(set(changed_paths))
    outside = sorted(set(changed_paths) - declared)
    causes = {gap for test in cases for gap in test["gaps"]}
    if outside:
        causes.add("changed_paths_outside_attribution")
    return {
        "schemaVersion": 1, "mode": "shadow",
        "compilerDigest": compiler_digest, "changedPaths": changed_paths, "outsideAttributedPaths": outside,
        "rawSelected": [test["testId"] for test in cases if test["reasons"]],
        "effectiveSuite": list(TEST_IDS), "requiresFullSuite": True,
        "fallback": {"required": bool(causes), "causes": sorted(causes)},
        "attributionElapsedNs": attribution_elapsed,
        "impactElapsedNs": sum(c.get("impactElapsedNs", 0) for test in cases for c in test["captures"]),
        "tests": cases,
    }
