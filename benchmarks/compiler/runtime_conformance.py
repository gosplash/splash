"""Grade Splash's execution paths against the public runtime conformance inventory."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile


REPO = Path(__file__).resolve().parents[2]
INVOICE = REPO / "benchmarks/ttcs/invoice"
sys.path.insert(0, str(INVOICE))
sys.path.insert(0, str(REPO / "testdata/closed"))

import embedding_oracle as embedding
import grade as invoice


INVOICE_SOURCES = {
    "invoice.reference": "oracle/testdata/splash/invoice.splash",
    "invoice.edited": "oracle/testdata/edited/splash/invoice.splash",
    "invoice.rounding-control": "task/testdata/splash/invoice.splash",
}
HOST_TESTS = {
    "governed.single-commit": "TestInventoryReservationCommitsOnceWithoutAmbientAuthority",
    "governed.batch-commit": "TestInventoryBatchCommitsAllLinesInOneDispatch",
    "governed.budget-denial": "TestHostCallBudgetAppliesAcrossReadsAndReservations",
    "governed.durable-outcome": "TestDurableReservationDoesNotRetryWithinInvocation",
}
HOST_SUBTESTS = {
    "TestDurableReservationDoesNotRetryWithinInvocation": ("default", "one_host_call"),
}
CASES = {
    **dict.fromkeys(INVOICE_SOURCES, "small-invoice"),
    "arithmetic.float": "floating-point",
    "closed.aggregates": "aggregate-results",
    **dict.fromkeys(HOST_TESTS, "trusted-reservation"),
}
LANES = {
    "go-build": {"small-invoice", "floating-point"},
    "vm-source": {"small-invoice", "aggregate-results"},
    "vm-artifact": {"small-invoice", "aggregate-results"},
    "vm-go-embedding": {"small-invoice", "aggregate-results"},
    "vm-governed-host": {"trusted-reservation"},
}
LANE_EVIDENCE = {
    "go-build": "supplied-compiler",
    "vm-source": "supplied-compiler",
    "vm-artifact": "supplied-compiler",
    "vm-go-embedding": "supplied-compiler-and-checkout-consumer",
    "vm-governed-host": "checkout-go-tests",
}
STATUSES = ("passed", "failed", "unsupported", "not_run")
COMPILER_PACKAGE = "gosplash.dev/splash/internal/compiler"


def run_matrix(selected, run_case):
    rows = []
    for lane, capabilities in LANES.items():
        for case, capability in CASES.items():
            row = {"lane": lane, "case": case, "capability": capability}
            if capability not in capabilities:
                row["status"] = "unsupported"
            elif lane not in selected:
                row["status"] = "not_run"
            else:
                evidence = {}
                try:
                    run_case(lane, case, evidence)
                except (OSError, ValueError, subprocess.TimeoutExpired) as err:
                    row.update(status="failed", detail=str(err))
                else:
                    row["status"] = "passed"
                if evidence:
                    row["evidence"] = evidence
            rows.append(row)
    return rows


def summarize(rows):
    counts = dict.fromkeys(STATUSES, 0)
    for row in rows:
        counts[row["status"]] += 1
    return counts


def require_go_test_pass(events, test, subtests=()):
    package_events = [event for event in events if event.get("Package") == COMPILER_PACKAGE]
    if not any(event.get("Action") == "pass" and "Test" not in event for event in package_events):
        raise ValueError(f"{COMPILER_PACKAGE} did not pass")
    for required in [test, *(f"{test}/{subtest}" for subtest in subtests)]:
        actions = [event.get("Action") for event in package_events if event.get("Test") == required
                   and event.get("Action") in ("run", "pass", "fail", "skip")]
        if actions != ["run", "pass"]:
            raise ValueError(f"{required} did not run and pass")


def go_environment():
    return {
        **os.environ, "GOENV": "off", "GOFLAGS": "", "GOWORK": "off",
        "GOTOOLCHAIN": "local", "GOPROXY": "off", "GOSUMDB": "off",
    }


def file_sha256(path):
    digest = hashlib.sha256()
    with path.open("rb") as source:
        for chunk in iter(lambda: source.read(128 * 1024), b""):
            digest.update(chunk)
    return digest.hexdigest()


def record_process(command, cwd, observation, digest_key, **options):
    try:
        result = embedding.execute(command, cwd, **options)
    except subprocess.TimeoutExpired as err:
        observation[digest_key] = hashlib.sha256(err.stdout or b"").hexdigest()
        observation.update(exitCode=None, timedOut=True)
        raise
    observation[digest_key] = hashlib.sha256(result.stdout).hexdigest()
    observation["exitCode"] = result.returncode
    return result


def go_host_case(test, evidence):
    observation = {
        "package": COMPILER_PACKAGE,
        "test": test,
        "requiredSubtests": list(HOST_SUBTESTS.get(test, ())),
    }
    evidence["goTest"] = observation
    result = record_process(
        ["go", "test", "-json", "-count=1", "-run", f"^{re.escape(test)}$", "./internal/compiler"],
        REPO, observation, "eventStreamSha256", env=go_environment(), timeout=120,
    )
    output = embedding.successful(result, test)
    require_go_test_pass((json.loads(line) for line in output.splitlines()), test, HOST_SUBTESTS.get(test, ()))


def observe_command(command, cwd, evidence, *, artifact=None, label="execution", expected_inputs=None):
    inputs = {"executableSha256": Path(command[0])}
    if artifact is not None:
        inputs["closedArtifactSha256"] = artifact
    measured = {key: file_sha256(path) for key, path in inputs.items()}
    if expected_inputs is not None and measured != expected_inputs:
        raise ValueError(f"{label}: execution inputs differ from the frozen proposal")
    observation = dict(measured)
    try:
        result = record_process(command, cwd, observation, "stdoutSha256")
    finally:
        if measured != {key: file_sha256(path) for key, path in inputs.items()}:
            raise ValueError(f"{label}: an execution input changed during observation")
        if "exitCode" in observation:
            evidence["execution"] = observation
    return result


def observe_execution(command, cwd, evidence, *, artifact=None, label="execution"):
    result = observe_command(command, cwd, evidence, artifact=artifact, label=label)
    return embedding.successful(result, label)


def native_output(compiler, entry, stage, execution_dir, evidence):
    output = stage / ("application.exe" if os.name == "nt" else "application")
    embedding.successful(
        embedding.execute([compiler, "build", entry, "--target", "native", "-o", output],
                          stage, env=go_environment(), timeout=90),
        "native build",
    )
    return observe_execution([output], execution_dir, evidence, label="native execution")


def vm_output(compiler, lane, entry, stage, execution_dir, evidence):
    artifact = None
    if lane == "vm-source":
        command = [compiler, "run", entry, "--backend", "vm"]
    else:
        artifact = stage / "application.spb"
        embedding.build_closed(compiler, entry, artifact, stage)
        if lane == "vm-artifact":
            command = [compiler, "run", artifact, "--backend", "vm"]
        else:
            command = [embedding.build_consumer(stage), artifact]
    return observe_execution(command, execution_dir, evidence, artifact=artifact, label=f"{lane} execution")


def staged_sources(stage):
    return {path.name: file_sha256(path) for path in sorted(stage.glob("*.splash"))}


def verified_fixture(compiler, entry, stage):
    files = staged_sources(stage)
    output = embedding.successful(
        embedding.execute([compiler, "check", entry, "--json"], stage), "fixture verification",
    )
    report = json.loads(output)
    identity = report.get("identity") if isinstance(report, dict) else None
    coverage = report.get("effectCoverage") if isinstance(report, dict) else None
    if (not isinstance(identity, dict) or report.get("schemaVersion") != 1 or report.get("verdict") != "verified"
            or not all(isinstance(identity.get(key), str) and identity[key] for key in ("sourceId", "analysisId"))
            or not isinstance(coverage, dict) or coverage.get("status") not in ("complete", "incomplete")):
        raise ValueError("compiler did not report a verified fixture identity")
    return {
        "entry": entry.name,
        "filesSha256": files,
        "sourceId": identity["sourceId"],
        "analysisId": identity["analysisId"],
        "effectCoverage": coverage["status"],
    }


def grade_case(compiler, lane, case, evidence):
    if lane == "vm-governed-host":
        go_host_case(HOST_TESTS[case], evidence)
        return

    with tempfile.TemporaryDirectory(prefix="splash-runtime-conformance-") as temporary:
        stage = Path(temporary)
        execution_dir = stage / "execution"
        execution_dir.mkdir()
        cases = None
        if case == "arithmetic.float":
            entry = stage / "arithmetic.splash"
            entry.write_text(
                "module arithmetic\n"
                "fn half(value: Float) -> Float { return value / 2.0 }\n"
                "fn main() { println(half(3.0)) }\n",
                encoding="utf-8",
            )
            expected = b"1.5\n"
        elif case == "closed.aggregates":
            for name in ("main.splash", "values.splash"):
                shutil.copyfile(embedding.ROOT / name, stage / name)
            entry = stage / embedding.ENTRY.name
            expected = embedding.OUTPUT
        else:
            oracle_path = stage / "cases.json"
            shutil.copyfile(INVOICE / "oracle/cases.json", oracle_path)
            expected = oracle_path.read_bytes()
            cases = invoice.read_cases(oracle_path)
            invoice.stage_candidate("splash-vm", INVOICE / INVOICE_SOURCES[case], cases, compiler, stage)
            entry = stage / invoice.SPLASH_DRIVER

        evidence["oracle"] = {
            "kind": "literal-output" if cases is None else "invoice-cases",
            "sha256": hashlib.sha256(expected).hexdigest(),
        }
        fixture = verified_fixture(compiler, entry, stage)
        evidence["fixture"] = fixture
        try:
            if lane == "go-build":
                output = native_output(compiler, entry, stage, execution_dir, evidence)
            else:
                output = vm_output(compiler, lane, entry, stage, execution_dir, evidence)
        finally:
            if staged_sources(stage) != fixture["filesSha256"]:
                raise ValueError("staged fixture source changed during observation")
        if cases is not None:
            invoice.check_conformance_output(output, cases, expect_rounding_failure=case == "invoice.rounding-control")
        elif output != expected:
            raise ValueError(f"{case} printed {output!r}, expected {expected!r}")


def compiler_build_settings(compiler):
    go = shutil.which("go")
    if go is None:
        return {}
    try:
        result = embedding.execute([go, "version", "-m", compiler], REPO, env=go_environment())
    except (OSError, subprocess.TimeoutExpired):
        return {}
    if result.returncode != 0:
        return {}
    return dict(line.removeprefix("\tbuild\t").split("=", 1)
                for line in result.stdout.decode("utf-8", errors="replace").splitlines()
                if line.startswith("\tbuild\tvcs.") and "=" in line)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("compiler", type=Path, help="path to the prebuilt Splash CLI")
    parser.add_argument("--lane", choices=LANES, action="append",
                        help="run only the selected lane (repeatable, defaults to all lanes)")
    args = parser.parse_args(argv)
    try:
        compiler = args.compiler.resolve(strict=True)
        compiler_hash = file_sha256(compiler)
        revision = subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=REPO, text=True, timeout=15).strip()
        checkout_status = subprocess.check_output(["git", "status", "--porcelain"], cwd=REPO, timeout=15)
    except (OSError, subprocess.SubprocessError) as err:
        print(f"runtime conformance setup failed: {err}", file=sys.stderr)
        return 2
    selected = set(args.lane or LANES)
    rows = run_matrix(selected, lambda lane, case, evidence: grade_case(compiler, lane, case, evidence))
    counts = summarize(rows)
    compiler_settings = compiler_build_settings(compiler)
    try:
        if file_sha256(compiler) != compiler_hash:
            raise ValueError("compiler bytes changed")
        if subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=REPO, text=True, timeout=15).strip() != revision:
            raise ValueError("checkout revision changed")
        if subprocess.check_output(["git", "status", "--porcelain"], cwd=REPO, timeout=15) != checkout_status:
            raise ValueError("checkout status changed")
        for row in rows:
            if row["lane"] in ("vm-source", "vm-artifact"):
                execution = row.get("evidence", {}).get("execution")
                if execution is not None and execution["executableSha256"] != compiler_hash:
                    raise ValueError("measured VM executable differs from the supplied compiler")
    except (OSError, ValueError, subprocess.SubprocessError) as err:
        print(f"runtime conformance identity check failed: {err}", file=sys.stderr)
        return 2
    print(json.dumps({
        "schemaVersion": 1,
        "checkoutRevision": revision,
        "checkoutDirty": bool(checkout_status),
        "compilerSha256": compiler_hash,
        "compilerBuildRevision": compiler_settings.get("vcs.revision"),
        "compilerBuildModified": {"true": True, "false": False}.get(compiler_settings.get("vcs.modified")),
        "laneEvidenceSources": LANE_EVIDENCE,
        "evidenceMode": "local-observation",
        "selectedLanes": [lane for lane in LANES if lane in selected],
        "counts": counts,
        "results": rows,
    }, indent=2))
    return 1 if counts["failed"] else 0


if __name__ == "__main__":
    raise SystemExit(main())
