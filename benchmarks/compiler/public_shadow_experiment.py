"""Measure a shadow proposal against every public test command on pinned fixtures."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile
import time

from public_test_attribution import (
    INVOICE, INVOICE_CASES, INVOICE_GRADER, INVOICE_REFERENCE, ROOT,
    WAREHOUSE_HOST, WAREHOUSE_VM, build_report, digest,
)
from public_test_shadow import TEST_IDS, index_tests, local_path, propose, require_exact_root_capability

FIXTURES = Path(__file__).with_name("public_shadow_fixtures.json")
HARNESS_FILES = ("public_test_attribution.py", "public_test_shadow.py", "public_shadow_experiment.py")
NATIVE_REFERENCE = f"{INVOICE}/oracle/testdata/go/invoice.go"
NATIVE_MONITOR = "monitor.invoice.native-go"
SURVIVOR_PROBE = "probe.invoice.survivor"
ALLOWED_EDITS = {INVOICE_REFERENCE, NATIVE_REFERENCE, f"{WAREHOUSE_VM}/pricing.splash",
                 f"{WAREHOUSE_VM}/fixture.json", f"{WAREHOUSE_HOST}/oracle.go",
                 f"{WAREHOUSE_HOST}/commit.splash"}
COMPILER_ARCHIVE_PATHS = ("go.mod", "cmd/splash", "internal")
ARCHIVE_PATHS = (
    *COMPILER_ARCHIVE_PATHS, WAREHOUSE_VM, WAREHOUSE_HOST,
    INVOICE_CASES, INVOICE_GRADER, INVOICE_REFERENCE, NATIVE_REFERENCE,
)


def save_json(path, obj):
    with path.open("x", encoding="utf-8") as output:
        json.dump(obj, output, indent=2, sort_keys=True)
        output.write("\n")


def stage_revision(root, revision, target, paths, option):
    if not re.fullmatch(r"[0-9a-f]{40}", revision):
        raise ValueError(f"{option} must be an exact 40-character commit ID")
    resolved = subprocess.check_output(
        ["git", "rev-parse", "--verify", revision + "^{commit}"], cwd=root, text=True,
    ).strip()
    if resolved != revision:
        raise ValueError(f"{option} did not resolve to the exact commit")
    target.mkdir()
    with subprocess.Popen(
        ["git", "archive", "--format=tar", revision, "--", *paths],
        cwd=root, stdout=subprocess.PIPE,
    ) as archive_process:
        with tarfile.open(fileobj=archive_process.stdout, mode="r|") as archive:
            for item in archive:
                path = target / local_path(item.name)
                if item.isdir():
                    path.mkdir(parents=True, exist_ok=True)
                elif item.isfile():
                    path.parent.mkdir(parents=True, exist_ok=True)
                    with archive.extractfile(item) as data, path.open("xb") as output:
                        shutil.copyfileobj(data, output)
                else:
                    raise ValueError(f"unsupported entry in the {option} archive")
        if archive_process.wait() != 0:
            raise ValueError(f"could not stage the {option} archive")


def harness_evidence(fixture_bytes):
    return {
        "fixtureManifestDigest": digest(fixture_bytes),
        "harnessDigests": {name: digest(FIXTURES.with_name(name).read_bytes()) for name in HARNESS_FILES},
    }


def read_fixtures(fixture_bytes):
    manifest = json.loads(fixture_bytes)
    fixtures = manifest["fixtures"]
    names = [fixture["fixture"] for fixture in fixtures]
    if (
        manifest["schemaVersion"] != 1 or not names or names[0] != "baseline"
        or len(names) != len(set(names)) or not all(re.fullmatch(r"[a-z0-9-]+", name) for name in names)
        or fixtures[0]["edits"] or fixtures[0]["expectedFailureWitnesses"]
    ):
        raise ValueError("invalid public shadow fixture manifest")
    return fixtures


def apply_fixture(directory, fixture):
    edited = set()
    hashes = fixture["inputHashes"]
    if set(hashes) - ALLOWED_EDITS:
        raise ValueError("fixture edits extend outside the fixed public inputs")
    for edit in fixture["edits"]:
        relative = edit["path"]
        if relative not in hashes:
            raise ValueError("fixture edit lacks a pinned input digest")
        path = directory / relative
        data = path.read_bytes()
        if relative not in edited and digest(data) != hashes[relative]["before"]:
            raise ValueError(f"{fixture['fixture']}: baseline input does not match {relative}")
        find, replace = (edit[key].encode("utf-8") for key in ("find", "replace"))
        if data.count(find) != 1:
            raise ValueError(f"{fixture['fixture']}: public edit does not match exactly once for {relative}")
        path.write_bytes(data.replace(find, replace, 1))
        edited.add(relative)
    if edited != set(hashes) or any(
        digest((directory / path).read_bytes()) != hashes[path]["after"] for path in edited
    ):
        raise ValueError(f"{fixture['fixture']}: edited public bytes differ from their predeclared digests")


def snapshot_digest(directory):
    contents = hashlib.sha256()
    for path in sorted(directory.rglob("*")):
        if path.is_file():
            key = path.relative_to(directory).as_posix().encode("utf-8")
            contents.update(len(key).to_bytes(8, "big"))
            contents.update(key)
            contents.update(hashlib.sha256(path.read_bytes()).digest())
    return "sha256:" + contents.hexdigest()


def run_command(argv, cwd, env, output, label, *, phase):
    start = time.perf_counter_ns()
    try:
        completed = subprocess.run(argv, cwd=cwd, env=env, capture_output=True, check=False, timeout=120)
        status, stdout, stderr = completed.returncode, completed.stdout, completed.stderr
        fault = None if status >= 0 else "signal"
    except subprocess.TimeoutExpired as error:
        status, stdout, stderr, fault = None, error.stdout or b"", error.stderr or b"", "timeout"
    except OSError as error:
        status, stdout, stderr, fault = None, b"", str(error).encode("utf-8"), "spawn_error"
    elapsed = time.perf_counter_ns() - start
    paths = {}
    for stream, data in (("stdout", stdout), ("stderr", stderr)):
        name = f"{label}.{stream}"
        with (output / name).open("xb") as log:
            log.write(data)
        paths[stream] = {"path": name, "digest": digest(data)}
    return {
        "phase": phase, "exitCode": status, "fault": fault, "elapsedNs": elapsed, "logs": paths,
    }, stderr.decode("utf-8", errors="replace")


def governed_source_observation(diagnostics, captures):
    boundary = re.match(r"([^/\s]+\.splash) (analysis|verification): ([^\n]+)", diagnostics)
    if boundary is None:
        return None
    entry, phase, detail = boundary.groups()
    if phase == "analysis" and detail.startswith(("type errors", "parse errors in ")):
        status = "rejected"
    elif phase == "verification" and detail.startswith("safety errors (rejected)"):
        status = "rejected"
    elif phase == "verification" and detail.startswith("safety verification indeterminate"):
        status = "indeterminate"
    else:
        return None

    inspected = next(
        (row["candidateVerification"]["status"] for row in captures if row.get("entry") == entry), None,
    )
    agreement = "unavailable"
    if inspected in ("verified", "rejected", "indeterminate"):
        agreement = "agrees" if inspected == status else "disagrees"
    return {"entry": entry, "phase": phase, "status": status,
            "inspectionStatus": inspected, "inspectionStatusAgreement": agreement}


def source_boundary_verdicts(test_id, diagnostics, captures):
    boundary = re.search(
        r"(?m)^(?:(?:Warehouse VM 2\.0 oracle: VM exit [0-9]+:|grading failed: [^\n]+ run failed:) )?"
        r"(?:source analysis:|source verification indeterminate|safety errors \(rejected\)|safety verification indeterminate)",
        diagnostics,
    )
    invoice_check = test_id.startswith("invoice.") and re.search(r"(?m)^grading failed: [^\n]+ check failed:", diagnostics)
    return [row["candidateVerification"] for row in captures] if boundary or invoice_check else []


def classify(test_id, step, diagnostics, captures):
    if step["fault"] is not None or step["phase"] != "oracle":
        return "infrastructure_ungraded"
    if step["exitCode"] == 0:
        return "passed"
    if test_id == TEST_IDS[3]:
        observed = governed_source_observation(diagnostics, captures)
        if observed:
            if observed["status"] == "indeterminate":
                return "source_indeterminate"
            return "source_policy_rejected" if observed["phase"] == "verification" else "source_rejected"
    else:
        verification = source_boundary_verdicts(test_id, diagnostics, captures)
        if any(verdict["status"] == "indeterminate" for verdict in verification):
            return "source_indeterminate"
        rejected = [verdict for verdict in verification if verdict["status"] == "rejected"]
        if any("POLICY_VIOLATION" in verdict["diagnosticCodes"] for verdict in rejected):
            return "source_policy_rejected"
        if rejected:
            return "source_rejected"
    if step["exitCode"] != 1:
        return "infrastructure_ungraded"
    # The Invoice CLI separates output mismatch (1) from compile/run/setup errors (2).
    if test_id.startswith("invoice.") or test_id in (NATIVE_MONITOR, SURVIVOR_PROBE):
        return "behavioral_failure"
    # The Warehouse CLIs also use 1 for build, admission and input failures.
    # Only recognized oracle witnesses enter the behavioral denominator.
    if test_id == TEST_IDS[2]:
        known = (
            "report differs from literal expectations", "opening inventory differs from the fixture",
            "did not produce the full report", "returned an unexpected limit result",
            "repeated execution produced a different report", "report order count differs from the fixture",
            "trailing data after the end of the report", "report exceeds the fixture size limit",
            "rejection does not identify a requested line", "changed inventory despite rejection",
            "violates the allocation policy", "does not conserve", "monetary components do not reconcile",
            "is missing or out of sequence", "line count differs from the request", "differs from the request",
            "overships stock", "has the wrong fulfillment state", "malformed source did not fail type checking",
        )
        if any(witness in diagnostics for witness in known):
            return "behavioral_failure"
    else:
        if re.search(r"(?m)^[^:/\n]+: (?:error = |output = |dispatches = |stock = |audit |read SKU )", diagnostics):
            return "behavioral_failure"
    return "unclassified_oracle_failure"


def replay_lane(test, candidate, tools, environment, output, label, captures):
    steps = []
    oracle_started = False
    for index, recipe in enumerate(test["commands"]):
        oracle_started = index == len(test["commands"]) - 1
        argv = [tools.get(argument, argument) for argument in recipe["argv"]]
        step, diagnostics = run_command(
            argv, candidate / recipe["directory"], {**environment, **recipe["environmentOverrides"]},
            output, f"{label}.{index}", phase="oracle" if oracle_started else "build",
        )
        steps.append(step)
        if step["exitCode"] != 0 or step["fault"] is not None:
            break
    test_id = test["testId"]
    classification = classify(test_id, steps[-1], diagnostics, captures)
    outcome = {
        "testId": test_id, "steps": steps, "oracleStarted": oracle_started and steps[-1]["fault"] != "spawn_error",
        "classification": classification, "elapsedNs": sum(step["elapsedNs"] for step in steps),
    }
    if test_id == TEST_IDS[3] and classification in ("source_rejected", "source_policy_rejected", "source_indeterminate"):
        outcome["governedSourceObservation"] = governed_source_observation(diagnostics, captures)
    return outcome, diagnostics


def replay_monitor(test_id, candidate, argv, environment, output, label):
    return replay_lane(
        {"testId": test_id, "commands": [{"argv": argv, "directory": ".", "environmentOverrides": {}}]},
        candidate, {}, environment, output, label, (),
    )


def expected_matches(outcomes, fixture):
    expected = fixture["expectedFailureWitnesses"]
    mismatches = [
        test["testId"] for test, stderr in outcomes
        if (
            test["steps"][-1]["fault"] is not None
            or (test["testId"] not in expected and test["classification"] != "passed")
            or (test["testId"] in expected and (
                test["steps"][-1]["exitCode"] != 1 or expected[test["testId"]] not in stderr
                or test["classification"] not in ("behavioral_failure", "source_rejected", "source_policy_rejected")
            ))
        )
    ]
    return sorted(set(mismatches) | (set(expected) - {test["testId"] for test, _ in outcomes}))


def measurements(proposals, outcomes):
    behavioral, selected, escaped, raw, eligible, run, fallback = 0, 0, [], 0, 0, 0, 0
    causes = {}
    counts = {}
    outside_counts = {}
    unclassified = []
    infrastructure = []
    rejections = []
    indeterminate = []
    survivors = []
    baseline_failed = any(
        result["fixture"] == "baseline" and any(
            test["classification"] != "passed" for test in result["tests"] + result["monitors"]
        )
        for result in outcomes
    )
    for result in outcomes:
        proposal = proposals[result["fixture"]]["proposal"]
        raw += len(proposal["rawSelected"])
        eligible += len(TEST_IDS)
        if proposal["fallback"]["required"]:
            fallback += 1
        for cause in proposal["fallback"]["causes"]:
            causes[cause] = causes.get(cause, 0) + 1
        if result["survivedFixedSuite"]:
            survivors.append(result["fixture"])
        for test in result["monitors"] + result["probes"]:
            categories = outside_counts.setdefault(test["testId"], {})
            category = test["classification"]
            categories[category] = categories.get(category, 0) + 1
        for test in result["tests"]:
            run += int(test["oracleStarted"])
            category = test["classification"]
            counts[category] = counts.get(category, 0) + 1
            observed = {"fixture": result["fixture"], "testId": test["testId"],
                        "rawSelected": test["testId"] in proposal["rawSelected"]}
            if category == "behavioral_failure" and result["fixture"] != "baseline":
                behavioral += 1
                if observed["rawSelected"]:
                    selected += 1
                else:
                    escaped.append({"fixture": result["fixture"], "testId": test["testId"]})
            elif category == "unclassified_oracle_failure":
                unclassified.append(observed)
            elif category == "infrastructure_ungraded":
                infrastructure.append(observed)
            elif category in ("source_rejected", "source_policy_rejected"):
                rejections.append(observed)
            elif category == "source_indeterminate":
                indeterminate.append(observed)
    availability = "available" if behavioral else "no_classified_behavioral_failures"
    if unclassified or infrastructure:
        availability = "partial_classification"
    if baseline_failed:
        availability = "baseline_failed"
    return {
        "failureRecall": {
            "numerator": selected, "denominator": behavioral,
            "value": selected / behavioral if behavioral and not baseline_failed else None, "escapedFailures": escaped,
            "availability": availability,
        },
        "rawSelection": {"numerator": raw, "denominator": eligible, "fraction": raw / eligible if eligible else None},
        "effectiveRun": {"numerator": run, "denominator": eligible, "fraction": run / eligible if eligible else None},
        "fallback": {"numerator": fallback, "denominator": len(outcomes), "causes": causes},
        "primaryOutcomeCounts": counts,
        "unclassifiedOracleFailures": unclassified,
        "ungradedInfrastructureFailures": infrastructure,
        "sourceRejections": rejections,
        "sourceIndeterminate": indeterminate,
        "survivingFixtures": survivors,
        "outsideAttributionOutcomeCounts": outside_counts,
    }


def run_experiment(revision, output, limit, *, compiler_revision=None):
    initial = time.perf_counter_ns()
    root_evidence = "projection" if compiler_revision is None else "exact"
    fixture_bytes = FIXTURES.read_bytes()
    run_evidence = harness_evidence(fixture_bytes)
    fixtures = read_fixtures(fixture_bytes)
    go_overrides = {"GOENV": "off", "GOFLAGS": "", "GOEXPERIMENT": "", "GOTOOLCHAIN": "local", "GOWORK": "off"}
    environment = {**os.environ, **go_overrides}
    go = shutil.which("go", path=environment.get("PATH"))
    if go is None:
        raise ValueError("a local Go toolchain is required")
    tools = {"go": str(Path(go).resolve()), "python3": sys.executable}
    environment["PATH"] = os.pathsep.join((str(Path(tools["go"]).parent), environment.get("PATH", "")))
    toolchain = {
        "goEnvironmentOverrides": go_overrides,
        "goVersion": subprocess.check_output([tools["go"], "version"], env=environment, text=True).strip(),
        "goExecutableDigest": digest(Path(tools["go"]).read_bytes()),
        "pythonVersion": sys.version.split()[0],
        "pythonExecutableDigest": digest(Path(sys.executable).read_bytes()),
    }
    with tempfile.TemporaryDirectory(prefix="splash-public-shadow-") as temp:
        work = Path(temp).resolve()
        base = work / "base"
        stage_revision(ROOT, revision, base, ARCHIVE_PATHS, "--baseline")
        compiler_revision = revision if compiler_revision is None else compiler_revision
        compiler_source = base
        if compiler_revision != revision:
            compiler_source = work / "compiler-source"
            stage_revision(ROOT, compiler_revision, compiler_source, COMPILER_ARCHIVE_PATHS, "--compiler-commit")
        compiler = work / ("splash.exe" if os.name == "nt" else "splash")
        tools["{splash}"] = str(compiler)
        compiled, stderr = run_command(
            [tools["go"], "build", "-trimpath", "-o", str(compiler), "./cmd/splash"],
            compiler_source, environment, output, "compiler", phase="build",
        )
        if compiled["exitCode"] != 0 or compiled["fault"] is not None:
            raise ValueError("pinned compiler build failed: " + stderr)
        compiler_digest = digest(compiler.read_bytes())
        if root_evidence == "exact":
            require_exact_root_capability(compiler, work / "exact-root-capability")
        baseline = build_report(base, compiler)
        recipes = index_tests(baseline)
        setup_elapsed = time.perf_counter_ns() - initial
        proposals = {}
        for fixture in fixtures:
            start = time.perf_counter_ns()
            name = fixture["fixture"]
            directory = work / name
            shutil.copytree(base, directory)
            apply_fixture(directory, fixture)
            snapshot = snapshot_digest(directory)
            fixture_setup = time.perf_counter_ns() - start
            proposal = propose(
                base, directory, compiler, fixture["inputHashes"],
                baseline=baseline, limit=limit, root_evidence=root_evidence,
            )
            if proposal["compilerDigest"] != compiler_digest or snapshot_digest(directory) != snapshot:
                raise ValueError(f"{name}: compiler or candidate changed during attribution")
            proposals[name] = {"proposal": proposal, "snapshotDigest": snapshot, "setupElapsedNs": fixture_setup}
        if harness_evidence(FIXTURES.read_bytes()) != run_evidence:
            raise ValueError("public experiment inputs changed during proposal")
        proposal_path = output / "proposals.json"
        save_json(proposal_path, {
            "schemaVersion": 1, "baselineCommit": revision, "compilerCommit": compiler_revision,
            "compilerDigest": compiler_digest, "rootEvidence": root_evidence,
            "baselineSetupElapsedNs": setup_elapsed, "toolchain": toolchain, "fixtures": proposals,
            "impactLimit": limit, **run_evidence,
            "attribution": "trusted public suite; staged source only",
            "trustedCommands": [{"testId": test_id, "commands": recipes[test_id]["commands"]} for test_id in TEST_IDS],
        })
        proposal_digest = digest(proposal_path.read_bytes())

        outcomes = []
        for fixture in fixtures:
            name = fixture["fixture"]
            directory = work / name
            evidence = proposals[name]
            if snapshot_digest(directory) != evidence["snapshotDigest"] or digest(compiler.read_bytes()) != compiler_digest:
                raise ValueError(f"{name}: candidate or compiler changed after the proposal was saved")
            artifact = work / (name + "-governed" + compiler.suffix)
            arguments = {**tools, "{governedOracle}": str(artifact)}
            results = []
            start = time.perf_counter_ns()
            captured = {test["testId"]: test["captures"] for test in evidence["proposal"]["tests"]}
            for test_id in TEST_IDS:
                results.append(replay_lane(
                    recipes[test_id], directory, arguments, environment, output, f"{name}.{test_id}", captured.get(test_id, ()),
                ))
            full_elapsed = time.perf_counter_ns() - start
            monitor = replay_monitor(
                NATIVE_MONITOR, directory,
                [tools["python3"], "-B", INVOICE_GRADER, "--lane", "go", "--candidate", NATIVE_REFERENCE,
                 "--cases", INVOICE_CASES],
                environment, output, f"{name}.{NATIVE_MONITOR}",
            )
            probes = []
            if "syntheticProbe" in fixture:
                table = work / f"{name}-scratch-cases.json"
                save_json(table, fixture["syntheticProbe"])
                probes.append(replay_monitor(
                    SURVIVOR_PROBE, directory,
                    [tools["python3"], "-B", INVOICE_GRADER, "--lane", "splash-vm", "--splash", str(compiler),
                     "--candidate", INVOICE_REFERENCE, "--cases", str(table)],
                    environment, output, f"{name}.{SURVIVOR_PROBE}",
                ))
            if snapshot_digest(directory) != evidence["snapshotDigest"] or digest(compiler.read_bytes()) != compiler_digest:
                raise ValueError(f"{name}: candidate or compiler changed during replay")
            mismatches = expected_matches(results + [monitor] + probes, fixture)
            outcomes.append({
                "fixture": name, "family": fixture["kind"], "snapshotDigest": evidence["snapshotDigest"],
                "tests": [test for test, _ in results], "monitors": [monitor[0]], "probes": [test for test, _ in probes],
                "fullSuiteElapsedNs": full_elapsed, "expectationMismatches": mismatches,
                "survivedFixedSuite": (bool(fixture["edits"]) and fixture["kind"] != "outside_attribution"
                                       and all(test["classification"] == "passed" for test, _ in results)),
            })
            if name == "baseline" and mismatches:
                break
    if harness_evidence(FIXTURES.read_bytes()) != run_evidence:
        raise ValueError("public experiment inputs changed during replay")
    if digest(proposal_path.read_bytes()) != proposal_digest:
        raise ValueError("proposal ledger changed during replay")
    report = {
        "schemaVersion": 1, "baselineCommit": revision, "compilerCommit": compiler_revision,
        "compilerDigest": compiler_digest, "rootEvidence": root_evidence,
        "protocol": {
            "testIds": list(TEST_IDS), "proposalFile": "proposals.json", "proposalDigest": proposal_digest,
            "fullSuiteRequired": True, "observedToolchain": toolchain, "publicArchivePaths": list(ARCHIVE_PATHS),
            "impactLimit": limit, **run_evidence,
        },
        "measurements": measurements(proposals, outcomes), "outcomes": outcomes,
        "totalElapsedNs": time.perf_counter_ns() - initial,
    }
    save_json(output / "outcomes.json", report)
    return report


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--baseline", required=True, help="exact pinned public baseline commit")
    parser.add_argument("--compiler-commit", help="exact root-capable compiler source commit, omit for projection replay")
    parser.add_argument("--output", type=Path, required=True, help="new evidence directory outside the checkout")
    parser.add_argument("--limit", type=int, default=100, help="impact rows per capture")
    args = parser.parse_args(argv)
    if not 1 <= args.limit <= 100:
        parser.error("--limit must be between 1 and 100")
    try:
        output = args.output.resolve()
    except (OSError, RuntimeError, ValueError) as error:
        parser.exit(2, f"public shadow experiment: could not resolve output path: {error}\n")
    if output.is_relative_to(ROOT):
        parser.error("--output must be outside the checkout")
    try:
        output.mkdir(parents=True)
        report = run_experiment(args.baseline, output, args.limit, compiler_revision=args.compiler_commit)
    except (OSError, ValueError, subprocess.SubprocessError, tarfile.TarError) as error:
        parser.exit(2, f"public shadow experiment: {error}\n")
    print(json.dumps(report["measurements"], indent=2, sort_keys=True))
    return int(any(row["expectationMismatches"] for row in report["outcomes"]))


if __name__ == "__main__":
    sys.exit(main())
