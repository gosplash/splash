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
sys.path.insert(0, str(REPO / "examples/warehouse-vm2"))

import embedding_oracle as embedding
import grade as invoice
import oracle as warehouse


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
    "warehouse.vm2": "aggregate-results",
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
                try:
                    run_case(lane, case)
                except (OSError, ValueError, subprocess.TimeoutExpired) as err:
                    row.update(status="failed", detail=str(err))
                else:
                    row["status"] = "passed"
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


def go_host_case(test):
    output = embedding.successful(
        embedding.execute(["go", "test", "-json", "-count=1", "-run", f"^{re.escape(test)}$", "./internal/compiler"],
                          REPO, env=go_environment(), timeout=120),
        test,
    )
    require_go_test_pass((json.loads(line) for line in output.splitlines()), test, HOST_SUBTESTS.get(test, ()))


def native_output(compiler, entry, stage, execution_dir):
    output = stage / ("application.exe" if os.name == "nt" else "application")
    embedding.successful(
        embedding.execute([compiler, "build", entry, "--target", "native", "-o", output],
                          stage, env=go_environment(), timeout=90),
        "native build",
    )
    return embedding.successful(embedding.execute([output], execution_dir), "native execution")


def vm_output(compiler, lane, entry, stage, execution_dir):
    if lane == "vm-source":
        command = [compiler, "run", entry, "--backend", "vm"]
    else:
        artifact = stage / "application.spb"
        embedding.build_closed(compiler, entry, artifact, stage)
        if lane == "vm-artifact":
            command = [compiler, "run", artifact, "--backend", "vm"]
        else:
            command = [embedding.build_consumer(stage), artifact]
    return embedding.successful(embedding.execute(command, execution_dir), f"{lane} execution")


def grade_invoice(compiler, lane, case, stage, execution_dir):
    cases = invoice.read_cases(INVOICE / "oracle/cases.json")
    candidate = INVOICE / INVOICE_SOURCES[case]
    invoice.stage_candidate("splash-vm", candidate, cases, compiler, stage)
    entry = stage / invoice.SPLASH_DRIVER
    if lane == "go-build":
        output = native_output(compiler, entry, stage, execution_dir)
    else:
        output = vm_output(compiler, lane, entry, stage, execution_dir)
    invoice.check_conformance_output(output, cases, expect_rounding_failure=case == "invoice.rounding-control")


def grade_case(compiler, lane, case):
    if lane == "vm-governed-host":
        go_host_case(HOST_TESTS[case])
        return

    with tempfile.TemporaryDirectory(prefix="splash-runtime-conformance-") as temporary:
        stage = Path(temporary)
        execution_dir = stage / "execution"
        execution_dir.mkdir()
        if case == "arithmetic.float":
            entry = stage / "arithmetic.splash"
            entry.write_text(
                "module arithmetic\n"
                "fn half(value: Float) -> Float { return value / 2.0 }\n"
                "fn main() { println(half(3.0)) }\n",
                encoding="utf-8",
            )
            output = native_output(compiler, entry, stage, execution_dir)
            if output != b"1.5\n":
                raise ValueError(f"floating-point division returned {output!r}, want 1.5")
        elif case == "warehouse.vm2":
            output = vm_output(compiler, lane, warehouse.ROOT / "main.splash", stage, execution_dir)
            warehouse.check_report(output)
        else:
            grade_invoice(compiler, lane, case, stage, execution_dir)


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
        compiler_hash = hashlib.sha256(compiler.read_bytes()).hexdigest()
        revision = subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=REPO, text=True, timeout=15).strip()
        dirty = bool(subprocess.check_output(["git", "status", "--porcelain"], cwd=REPO, timeout=15))
    except (OSError, subprocess.SubprocessError) as err:
        print(f"runtime conformance setup failed: {err}", file=sys.stderr)
        return 2
    selected = set(args.lane or LANES)
    rows = run_matrix(selected, lambda lane, case: grade_case(compiler, lane, case))
    counts = summarize(rows)
    compiler_settings = compiler_build_settings(compiler)
    print(json.dumps({
        "schemaVersion": 1,
        "checkoutRevision": revision,
        "checkoutDirty": dirty,
        "compilerSha256": compiler_hash,
        "compilerBuildRevision": compiler_settings.get("vcs.revision"),
        "compilerBuildModified": {"true": True, "false": False}.get(compiler_settings.get("vcs.modified")),
        "laneEvidenceSources": LANE_EVIDENCE,
        "selectedLanes": [lane for lane in LANES if lane in selected],
        "counts": counts,
        "results": rows,
    }, indent=2))
    return 1 if counts["failed"] else 0


if __name__ == "__main__":
    raise SystemExit(main())
