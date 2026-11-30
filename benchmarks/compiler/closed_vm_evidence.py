"""Replay the closed pure-VM shadow controls using a prebuilt Splash binary."""

import argparse
import base64
import hashlib
import json
from pathlib import Path
import subprocess
import tempfile

ROOT = Path(__file__).resolve().parents[2]
SOURCE = b"""module verification_probe
fn total(a: Int, b: Int) -> Int { return a + b }
fn main() { println(total(19, 23)) }
"""
ORACLE = b"42\n"
LIMITS = b'{"instructions":100,"frames":4,"aggregateSlots":16,"outputBytes":32}\n'
BASE = {
    "main.splash": SOURCE,
    "oracle.txt": ORACLE,
    "limits.json": LIMITS,
    "unrelated.splash": b"module unrelated\nfn value() -> Int { return 1 }\n",
}

CONTROLS = (
    ("outside-source-change", {"unrelated.splash": BASE["unrelated.splash"].replace(b"1", b"9")},
     (), "unaffected", "passed"),
    ("dormant-source-change", {"main.splash": SOURCE + b"fn dormant() {}\n"},
     (), "required", "passed"),
    ("runtime-output-mismatch", {"main.splash": SOURCE.replace(b"19", b"18")},
     (), "required", "failed"),
    ("changed-oracle", {"oracle.txt": b"43\n"}, (), "fallback", "passed"),
    ("missing-oracle", {"oracle.txt": None}, (), "fallback", "passed"),
    ("tight-output-budget", {"limits.json": LIMITS.replace(b':32', b':1')}, (), "fallback", "failed"),
    ("unused-builtin-import", {"main.splash": SOURCE.replace(b"fn total", b"use std/inventory as stock\nfn total")},
     (), "fallback", "not_run"),
    ("mandatory-obligation", {}, ("--mandatory",), "required", "passed"),
    ("changed-executable-pin", {}, (), "fallback", "passed"),
)


def digest(data):
    return "sha256:" + hashlib.sha256(data).hexdigest()


def stage(directory, contents):
    directory.mkdir()
    for name, data in contents.items():
        if data is not None:
            (directory / name).write_bytes(data)


def output_inside_checkout(output, checkout):
    return output.is_relative_to(checkout) or any(
        ancestor.is_dir() and ancestor.samefile(checkout) for ancestor in output.parents
    )


def check_replay_output(control, side, prepared, result):
    if result["status"] == "not_run":
        return
    raw = base64.b64decode(result["outputBase64"], validate=True)
    if result["outputDigest"] != digest(raw) or result["bytecodeDigest"] != prepared["bytecodeDigest"]:
        raise ValueError(f"{control}: replay bytes differ from the recorded {side} evidence")
    if result["status"] == "passed" and raw != ORACLE:
        raise ValueError(f"{control}: {side} output differs from the literal oracle")
    if control == "runtime-output-mismatch" and side == "candidate":
        if raw != b"41\n" or result.get("reason") != "literal_oracle_mismatch":
            raise ValueError(f"{control}: candidate output did not establish the expected mismatch")


def run(splash, output):
    measured = digest(splash.read_bytes())
    controls = []
    with tempfile.TemporaryDirectory(prefix="splash-closed-vm-evidence-") as scratch:
        workspace = Path(scratch)
        baseline = workspace / "base"
        stage(baseline, BASE)
        for name, changes, options, decision, status in CONTROLS:
            candidate, evidence = workspace / name, output / name
            stage(candidate, {**BASE, **changes})
            expected = "sha256:" + "0" * 64 if name == "changed-executable-pin" else measured
            subprocess.run(
                [str(splash), "closed-vm-evidence", str(baseline), str(candidate), str(evidence),
                 "--expected-executable-digest", expected, *options],
                env={"PATH": ""}, check=True, timeout=30,
            )
            frozen = (evidence / "proposal.json").read_bytes()
            proposal = json.loads(frozen)
            replay = json.loads((evidence / "replay.json").read_bytes())
            measurement = proposal["measurement"]
            if (
                proposal["decision"] != decision or not proposal["requiresReplay"]
                or any(measurement[key] != measured for key in ("harnessDigest", "compilerDigest", "runtimeDigest"))
                or replay["proposalDigest"] != digest(frozen) or not replay["proposalMatched"]
                or not replay["measurementMatched"] or replay["base"]["status"] != "passed"
                or replay["candidate"]["status"] != status or replay["confirmedUnaffected"] != (decision == "unaffected")
            ):
                raise ValueError(f"{name}: closed-VM control differed from the expected outcome")
            for side in ("base", "candidate"):
                check_replay_output(name, side, proposal[side], replay[side])
            controls.append({
                "control": name, "decision": decision, "candidateReplay": status,
                "proposalDigest": replay["proposalDigest"], "evidence": name,
            })
    if digest(splash.read_bytes()) != measured:
        raise ValueError("the externally measured Splash binary changed during the controls")
    summary = {"schemaVersion": 1, "mode": "shadow", "requiresReplay": True,
               "independentExecutableDigest": measured, "controls": controls}
    with (output / "summary.json").open("x", encoding="utf-8") as destination:
        json.dump(summary, destination, indent=2)
        destination.write("\n")
    return summary


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--splash", required=True, type=Path, help="trusted prebuilt compiler")
    parser.add_argument("--output", required=True, type=Path, help="new directory outside the checkout")
    args = parser.parse_args()
    try:
        splash, output = args.splash.resolve(strict=True), args.output.resolve()
        if not splash.is_file() or output_inside_checkout(output, ROOT):
            raise ValueError("use a regular Splash executable and an output directory outside the checkout")
        output.mkdir()
        summary = run(splash, output)
    except (KeyError, OSError, RuntimeError, subprocess.SubprocessError, TypeError, ValueError) as error:
        parser.exit(1, f"closed VM controls: {error}\n")
    print(f"Replayed {len(summary['controls'])} closed pure-VM shadow controls with no Go on PATH.")


if __name__ == "__main__":
    main()
