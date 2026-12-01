"""Grade a prebuilt external Go consumer and both CLI lanes on public fixtures."""

import argparse
import base64
import importlib.util
import json
import os
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

import oracle as warehouse

ROOT = Path(__file__).resolve().parent
REPO = ROOT.parents[1]
INVOICE = REPO / "benchmarks/ttcs/invoice"
OUTPUT_BYTES = 1396


def execute(command, cwd, *, env=None, timeout=15):
    return subprocess.run(
        command, cwd=cwd, env={"PATH": ""} if env is None else env,
        capture_output=True, timeout=timeout,
    )


def successful(result, label):
    if result.returncode or result.stderr:
        raise ValueError(f"{label} exited {result.returncode} with diagnostic {result.stderr!r}")
    return result.stdout


def rejected(result, label, output, diagnostic):
    if (result.returncode, result.stdout) != (1, output) or diagnostic not in result.stderr:
        raise ValueError(
            f"{label} returned exit {result.returncode}, {len(result.stdout)} output bytes, "
            f"and diagnostic {result.stderr!r}"
        )


def build_consumer(stage):
    module = stage / "external"
    module.mkdir()
    shutil.copyfile(ROOT / "testdata/embed/main.go", module / "main.go")
    go_version = next(line for line in (REPO / "go.mod").read_text().splitlines() if line.startswith("go "))
    replacement = json.dumps(str(REPO), ensure_ascii=False)
    (module / "go.mod").write_text(
        f"module splash-embedding-conformance\n\n{go_version}\n\n"
        f"require gosplash.dev/splash v0.0.0\nreplace gosplash.dev/splash => {replacement}\n",
        encoding="utf-8",
    )
    output = stage / ("warehouse-embed.exe" if os.name == "nt" else "warehouse-embed")
    env = {
        **os.environ, "CGO_ENABLED": "0", "GOENV": "off", "GOFLAGS": "", "GOWORK": "off",
        "GOTOOLCHAIN": "local", "GOPROXY": "off", "GOSUMDB": "off", "GOVCS": "*:off",
    }
    successful(
        execute(
            ["go", "build", "-mod=readonly", "-trimpath", "-buildvcs=false", "-o", output, "."],
            module, env=env, timeout=120,
        ),
        "external Go build",
    )
    return output


def build_closed(compiler, entry, artifact, cwd):
    successful(execute([compiler, "build", entry, "--target", "vm", "-o", artifact], cwd), "closed build")


def grade_warehouse(compiler, embed, stage, runtime, *, run_embedded=execute):
    entry = ROOT / "main.splash"
    closed = stage / "warehouse.spb"
    build_closed(compiler, entry, closed, stage)
    vm_limits = ["--max-instructions", str(warehouse.INSTRUCTIONS), "--max-aggregate-slots", str(warehouse.AGGREGATE_SLOTS)]
    source = successful(execute([compiler, "run", entry, "--backend", "vm", *vm_limits], runtime), "Warehouse source")
    portable = successful(execute([compiler, "run", closed, "--backend", "vm", *vm_limits], runtime), "Warehouse portable")
    embedded = successful(
        run_embedded([embed, *vm_limits, "--max-output-bytes", str(OUTPUT_BYTES), closed], runtime), "Warehouse embedded"
    )
    if source != portable or source != embedded or len(embedded) != OUTPUT_BYTES:
        raise ValueError("Warehouse source, portable and embedded output must match at the exact limits")

    fixture = json.loads((ROOT / "fixture.json").read_text())
    expected = json.loads((ROOT / "expected.json").read_text())
    warehouse.validate_fixture(fixture)
    report = warehouse.decode_report(embedded)
    warehouse.check_conservation(fixture, report)
    if report != expected:
        raise ValueError("embedded Warehouse output differs from literal expectations")

    final_line_omitted = embedded.removesuffix(b"end\n")
    for flag, bound, output, diagnostic in (
        ("--max-instructions", warehouse.INSTRUCTIONS, embedded, b"SPLASH_VM_INSTRUCTION_LIMIT"),
        ("--max-aggregate-slots", warehouse.AGGREGATE_SLOTS, final_line_omitted, b"SPLASH_VM_AGGREGATE_SLOT_LIMIT"),
        ("--max-output-bytes", OUTPUT_BYTES, final_line_omitted, b"SPLASH_VM_OUTPUT_LIMIT"),
    ):
        rejected(run_embedded([embed, flag, str(bound - 1), closed], runtime), f"Warehouse {flag} one under", output, diagnostic)
    rejected(run_embedded([embed, "--pre-canceled", closed], runtime), "Warehouse pre-canceled", b"", b"context canceled")

    print(f"Warehouse passed all {len(report['orders'])} orders and exact embedded limits")


def grade_governed_admission(compiler, embed, stage, runtime, *, run_embedded=execute):
    emission = successful(
        execute([compiler, "emit-governed-vm", REPO / "testdata/governed/commit.splash"], stage),
        "governed fixture build",
    )
    governed = stage / "governed.spb"
    governed.write_bytes(base64.b64decode(json.loads(emission)["artifact"]["bytes"], validate=True))
    rejected(run_embedded([embed, governed], runtime), "governed admission", b"", b"unsupported closed bytecode profile")


def grade_invoice(compiler, embed, stage, runtime, *, run_embedded=execute):
    spec = importlib.util.spec_from_file_location("reference_invoice_grader", INVOICE / "grade.py")
    grader = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(grader)
    cases = grader.read_cases(INVOICE / "oracle/cases.json")
    for name, candidate in (
        ("reference", "oracle/testdata/splash/invoice.splash"),
        ("edited", "oracle/testdata/edited/splash/invoice.splash"),
        ("rounding control", "task/testdata/splash/invoice.splash"),
    ):
        with tempfile.TemporaryDirectory(dir=stage) as temporary:
            prepared = Path(temporary)
            _, source = grader.stage_candidate("splash-vm", INVOICE / candidate, cases, compiler, prepared)
            artifact = prepared / "invoice.spb"
            build_closed(compiler, grader.SPLASH_DRIVER, artifact, prepared)
            outputs = []
            for lane, run, command, cwd in (
                ("source", execute, source, prepared),
                ("portable", execute, [compiler, "run", artifact, "--backend", "vm"], runtime),
                ("embedded", run_embedded, [embed, artifact], runtime),
            ):
                label = f"invoice {name} {lane}"
                output = successful(run(command, cwd), label)
                mismatch = grader.output_mismatch(output.decode("ascii").splitlines(), cases)
                if name == "rounding control":
                    if mismatch is None or not mismatch.startswith("half-cent rounds up:"):
                        raise ValueError(f"{label} failed to expose the rounding error (mismatch {mismatch!r})")
                elif mismatch is not None:
                    raise ValueError(f"{label} differs from the invoice oracle ({mismatch})")
                outputs.append(output)
            if outputs[0] != outputs[1] or outputs[0] != outputs[2]:
                raise ValueError(f"invoice {name} output differs across source, portable and embedded lanes")
        status = "rejected as expected" if name == "rounding control" else "passes"
        print(f"Invoice {name} {status} across all three lanes ({len(cases)} public cases)")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("splash", type=Path, help="path to the prebuilt Splash CLI")
    args = parser.parse_args()
    try:
        compiler = args.splash.resolve(strict=True)
        with tempfile.TemporaryDirectory(prefix="splash-embedded-conformance-") as temporary:
            stage = Path(temporary)
            runtime = stage / "empty"
            runtime.mkdir()
            embed = build_consumer(stage)
            grade_warehouse(compiler, embed, stage, runtime)
            grade_governed_admission(compiler, embed, stage, runtime)
            grade_invoice(compiler, embed, stage, runtime)
            if any(runtime.iterdir()):
                raise ValueError("artifact runtime left files in the empty working directory")
    except (OSError, ValueError, subprocess.TimeoutExpired) as err:
        print(f"Go embedding conformance failed ({err})", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
